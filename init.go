package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

const initUsage = "usage: filestash-indexer init --root ABS --state ABS [--admin]"

type initResult struct {
	Root           string `json:"root"`
	State          string `json:"state"`
	TokenFile      string `json:"token_file"`
	AdminTokenFile string `json:"admin_token_file,omitempty"`
}

// init reserves a new state directory. Never adopt an existing directory,
// overwrite credentials, walk the library, or remove files on failure.
func runInit(args []string, out io.Writer) error {
	options := flag.NewFlagSet("init", flag.ContinueOnError)
	options.SetOutput(io.Discard)
	root := options.String("root", "", "existing library directory")
	state := options.String("state", "", "new private state directory")
	admin := options.Bool("admin", false, "also create admin.token")
	if err := options.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, initUsage)
		return err
	} else if err != nil || options.NArg() != 0 || !filepath.IsAbs(*root) || !filepath.IsAbs(*state) {
		return errors.New(initUsage)
	}
	source, err := canonical(*root)
	if err != nil {
		return fmt.Errorf("open library: %w", err)
	}
	parentPath, name, err := privateLocation(*state, source)
	if err != nil {
		return err
	}
	target := filepath.Join(parentPath, name)
	parent, err := os.OpenRoot(parentPath)
	if err != nil {
		return err
	}
	defer parent.Close()
	dir, err := createPrivateState(parent, name)
	if err != nil {
		return fmt.Errorf("create new private --state directory: %w", err)
	}
	defer dir.Close()

	// Reserve the database with private permissions before SQLite opens it.
	file, err := dir.OpenFile("catalog.sqlite", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	c, err := openCatalog(source, target)
	if err != nil {
		return err
	}
	c.close()

	result := initResult{Root: source, State: target, TokenFile: filepath.Join(target, "api.token")}
	if err = writeInitToken(dir, "api.token"); err != nil {
		return err
	}
	if *admin {
		if err = writeInitToken(dir, "admin.token"); err != nil {
			return err
		}
		result.AdminTokenFile = filepath.Join(target, "admin.token")
	}
	return json.NewEncoder(out).Encode(result)
}

func writeInitToken(dir *os.Root, name string) error {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.WriteString(base64.RawURLEncoding.EncodeToString(raw[:])); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Resolve the existing parent before comparing paths. An alternate spelling
// or a mounted alias of the library must not turn initialization into a write
// inside it.
func privateLocation(dest string, excluded ...string) (string, string, error) {
	target := filepath.Clean(dest)
	name := filepath.Base(target)
	parent, err := canonical(filepath.Dir(target))
	if err != nil || !validRelative(name) {
		return "", "", errors.New("provide an absolute directory path under an existing parent")
	}
	target = filepath.Join(parent, name)
	overlap := errors.New("root, state and cache must be separate directories")
	for _, other := range excluded {
		if within(other, target) || within(target, other) {
			return "", "", overlap
		}
		info, e := os.Stat(other)
		if e != nil || !info.IsDir() {
			return "", "", errors.New("expected existing directory")
		}
		for p := parent; ; p = filepath.Dir(p) {
			ancestor, e := os.Stat(p)
			if e != nil {
				return "", "", e
			}
			if os.SameFile(info, ancestor) {
				return "", "", overlap
			}
			if filepath.Dir(p) == p {
				break
			}
		}
	}
	return parent, name, nil
}
