package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

type mcpGrant struct {
	Name      string `json:"name"`
	Folder    string `json:"folder"`
	Previews  bool   `json:"previews"`
	Originals bool   `json:"originals"`
	Faces     bool   `json:"faces"`
	Locations bool   `json:"locations"`
	Semantic  bool   `json:"semantic"`
	Expires   int64  `json:"expires"`
}

const mcpPrefix = "fsi_"
const mcpRandomBytes = 32

var mcpName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var errMCPDuplicate = errors.New("MCP client name already in use")
var errMCPUnknown = errors.New("unknown MCP client")
var errMCPDenied = errors.New("invalid or expired MCP credential")
var mcpTokenSize = len(mcpPrefix) + base64.RawURLEncoding.EncodedLen(mcpRandomBytes)

func (c *catalog) authenticateMCP(ctx context.Context, token string) (mcpGrant, error) {
	if len(token) != mcpTokenSize || !strings.HasPrefix(token, mcpPrefix) {
		return mcpGrant{}, errMCPDenied
	}
	digest := sha256.Sum256([]byte(token))
	var g mcpGrant
	err := c.db.QueryRowContext(ctx, "SELECT name,folder,previews,originals,faces,locations,semantic,expires FROM mcp_clients WHERE token_hash=?", digest[:]).
		Scan(&g.Name, &g.Folder, &g.Previews, &g.Originals, &g.Faces, &g.Locations, &g.Semantic, &g.Expires)
	if err != nil || g.Expires <= time.Now().Unix() || !mcpName.MatchString(g.Name) || (g.Folder != "." && !validRelative(g.Folder)) {
		return mcpGrant{}, errMCPDenied
	}
	return g, nil
}

func mcpCommand(args []string) error {
	return runMCPCommand(args, os.Stdout)
}

func runMCPCommand(args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != "issue" && args[0] != "list" && args[0] != "revoke") {
		return errors.New("usage: mcp issue|list|revoke --state ABS")
	}
	op := args[0]
	opts := flag.NewFlagSet(op, flag.ContinueOnError)
	opts.SetOutput(io.Discard) // Never echo unexpected command-line arguments.
	state := opts.String("state", "", "initialized private catalog directory")
	var g mcpGrant
	var ttl time.Duration
	if op != "list" {
		opts.StringVar(&g.Name, "name", "", "client name")
	}
	if op == "issue" {
		opts.StringVar(&g.Folder, "folder", "", "relative folder or . for the whole library")
		opts.DurationVar(&ttl, "ttl", 720*time.Hour, "credential lifetime")
		opts.BoolVar(&g.Previews, "previews", false, "allow previews")
		opts.BoolVar(&g.Originals, "originals", false, "allow reading original files")
		opts.BoolVar(&g.Faces, "faces", false, "allow face groups and names")
		opts.BoolVar(&g.Locations, "locations", false, "allow EXIF including precise coordinates")
		opts.BoolVar(&g.Semantic, "semantic", false, "allow description search and visual similarity")
	}
	if opts.Parse(args[1:]) != nil || opts.NArg() != 0 {
		return errors.New("invalid mcp arguments")
	}
	if op != "list" && !mcpName.MatchString(g.Name) {
		return errors.New("provide --name matching [a-z0-9][a-z0-9_-]{0,63}")
	}
	if op == "issue" {
		if g.Folder != "." && !validRelative(g.Folder) {
			return errors.New("provide --folder as a relative folder or . for the whole library")
		}
		if ttl < time.Second || ttl > 365*24*time.Hour {
			return errors.New("provide --ttl from 1s through 8760h")
		}
	}
	dir, err := canonical(*state)
	if err != nil {
		return errors.New("provide --state as an existing absolute directory")
	}
	db, err := openGrantDB(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	tokenPath := filepath.Join(dir, "mcp-"+g.Name+".token")
	ctx := context.Background()
	if op == "issue" {
		g.Expires = time.Now().Add(ttl).Unix()
		if _, err = issueMCP(ctx, db, g, tokenPath); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(struct {
			mcpGrant
			TokenFile string `json:"token_file"`
		}{g, tokenPath})
	}
	if op == "revoke" {
		return revokeMCP(ctx, db, g.Name, tokenPath)
	}
	grants, err := listMCP(ctx, db)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(grants)
}

// Upgrade existing keys without changing their permissions or token hashes.
// Listing an unused catalog never creates a credentials table.
func prepareMCP(ctx context.Context, db *sql.DB, create bool) (bool, error) {
	if create {
		if _, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS mcp_clients (
			name TEXT PRIMARY KEY, folder TEXT NOT NULL, previews INTEGER NOT NULL,
			expires INTEGER NOT NULL, token_hash BLOB UNIQUE NOT NULL,
			originals INTEGER NOT NULL DEFAULT 0 CHECK(originals IN (0,1)))`); err != nil {
			return false, err
		}
	}
	// Defaults deliberately deny all future capabilities for existing keys.
	for _, column := range []string{"originals", "faces", "locations", "semantic"} {
		var exists, upgraded bool
		const check = `SELECT count(*)>0, count(*) FILTER(WHERE name=?)>0 FROM pragma_table_info('mcp_clients')`
		if err := db.QueryRowContext(ctx, check, column).Scan(&exists, &upgraded); err != nil || !exists {
			return false, err
		}
		if upgraded {
			continue
		}
		_, err := db.ExecContext(ctx, "ALTER TABLE mcp_clients ADD COLUMN "+column+" INTEGER NOT NULL DEFAULT 0 CHECK("+column+" IN (0,1))")
		// A concurrent CLI or service startup may already have done the migration.
		if err != nil && (db.QueryRowContext(ctx, check, column).Scan(&exists, &upgraded) != nil || !upgraded) {
			return false, err
		}
	}
	return true, nil
}

func listMCP(ctx context.Context, db *sql.DB) ([]mcpGrant, error) {
	grants := []mcpGrant{}
	if exists, err := prepareMCP(ctx, db, false); err != nil || !exists {
		return grants, err
	}
	rows, err := db.QueryContext(ctx, "SELECT name,folder,previews,originals,faces,locations,semantic,expires FROM mcp_clients ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var g mcpGrant
		if err = rows.Scan(&g.Name, &g.Folder, &g.Previews, &g.Originals, &g.Faces, &g.Locations, &g.Semantic, &g.Expires); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// Use the running indexer's WAL without opening its library or initializing a new database.
func openGrantDB(dir string) (*sql.DB, error) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
		return nil, errors.New("--state must be a private directory")
	}
	if err := checkCatalogPaths(dir); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", catalogDSN(dir, false))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var root, mode string
	if db.QueryRow("SELECT root FROM library WHERE id=1").Scan(&root) != nil ||
		!filepath.IsAbs(root) || within(root, dir) || within(dir, root) ||
		db.QueryRow("PRAGMA journal_mode").Scan(&mode) != nil || mode != "wal" {
		db.Close()
		return nil, errors.New("--state must be an initialized indexer catalog")
	}
	return db, nil
}

// The CLI supplies a private output path. The admin endpoint returns the secret
// once over its authenticated channel and never creates a file.
func issueMCP(ctx context.Context, db *sql.DB, g mcpGrant, path string) (string, error) {
	if _, err := prepareMCP(ctx, db, true); err != nil {
		return "", err
	}
	buf := make([]byte, mcpRandomBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := mcpPrefix + base64.RawURLEncoding.EncodeToString(buf)
	digest := sha256.Sum256([]byte(token))
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO mcp_clients(name,folder,previews,originals,faces,locations,semantic,expires,token_hash)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(name) DO NOTHING`, g.Name, g.Folder, g.Previews, g.Originals, g.Faces, g.Locations, g.Semantic, g.Expires, digest[:])
	if err != nil {
		return "", err
	}
	if n, err := result.RowsAffected(); err != nil {
		return "", err
	} else if n == 0 {
		return "", errMCPDuplicate
	}
	if path == "" {
		if err = tx.Commit(); err != nil {
			return "", err
		}
		return token, nil
	}
	// Publish the grant only after its private file is completely written.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(token)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return "", err
}

func revokeMCP(ctx context.Context, db *sql.DB, name, path string) error {
	if exists, err := prepareMCP(ctx, db, false); err != nil {
		return err
	} else if !exists {
		return errMCPUnknown
	}
	// Revoke first, even if the operator has moved or replaced the token file.
	var want []byte
	err := db.QueryRowContext(ctx, "DELETE FROM mcp_clients WHERE name=? RETURNING token_hash", name).Scan(&want)
	if errors.Is(err, sql.ErrNoRows) {
		return errMCPUnknown
	}
	if err != nil || path == "" {
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || isLink(info) || !info.Mode().IsRegular() || info.Size() != int64(mcpTokenSize) {
		return errors.New("client revoked, unsafe or changed token file left in place")
	}
	token, err := os.ReadFile(path)
	got := sha256.Sum256(token)
	if err != nil || !bytes.Equal(got[:], want) {
		return errors.New("client revoked, unreadable or changed token file left in place")
	}
	return os.Remove(path)
}
