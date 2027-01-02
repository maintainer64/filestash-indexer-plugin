package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"modernc.org/sqlite"
)

var badQuery = errors.New("invalid parameters")

// Only invoked for explicit filename date queries. The photo archive uses
// YYYY-MM-DD... names, and filesystem dates often reflect an import instead.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("filename_day", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		p, ok := args[0].(string)
		if !ok {
			return nil, nil
		}
		base := path.Base(p)
		if len(base) < 10 {
			return nil, nil
		}
		day, err := time.Parse(time.DateOnly, base[:10])
		if err != nil {
			return nil, nil
		}
		return day.UnixMilli(), nil
	})
}

// BINARY range for a slash-terminated prefix. '0' immediately follows '/'.
// Unlike LIKE, this is case-sensitive and treats '_' and '%' literally.
func pathRange(prefix string) (string, []any) {
	if prefix == "" {
		return "1=1", nil
	}
	return "path>=? AND path<?", []any{prefix, strings.TrimSuffix(prefix, "/") + "0"}
}

func page(q url.Values) (limit, offset int, err error) {
	limit = 100
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 500 {
			return 0, 0, badQuery
		}
	}
	if q.Has("offset") {
		offset, err = strconv.Atoi(q.Get("offset"))
		if err != nil || offset < 0 {
			return 0, 0, badQuery
		}
	}
	return
}

func (c *catalog) list(ctx context.Context, q url.Values) (any, error) {
	return c.queryPage(ctx, q, "", q.Get("live") == "1", c.smartSettings())
}

// scope is trusted, slash-terminated and never comes from a query parameter.
// Resolve filters below it before pagination and return only relative names.
func (c *catalog) filePage(ctx context.Context, q url.Values, scope string) ([]file, error) {
	// Scoped MCP queries always return ordinary files, never companion paths or stamps.
	grant, _ := ctx.Value(grantContextKey{}).(mcpGrant)
	rows, err := c.queryPage(ctx, q, scope, false, smartForGrant(c.smartSettings(), grant))
	// Face rectangles belong only to the local Filestash viewer.
	for _, f := range rows {
		if f.Smart != nil {
			for i := range f.Smart.People {
				f.Smart.People[i].Box = nil
			}
		}
	}
	return rows, err
}

type motionFile struct {
	Path     string `json:"path"`
	Size     int64  `json:"bytes"`
	Modified int64  `json:"modified_ms"`
}

// A dirty parent directory invalidates the association immediately, even
// before the watcher's settle period expires. Recheck both versions.
const pagePairs = `WITH moved AS MATERIALIZED (SELECT path FROM dirty WHERE tree=1),
 pairs AS MATERIALIZED (
 SELECT p.path AS photo,v.path AS video,v.size AS bytes,v.modified AS mtime,
 p.size AS still_bytes,p.modified AS still_mtime FROM live_pairs l
 JOIN files p ON p.path=l.photo AND p.stamp=l.photo_stamp AND p.kind='photo'
 JOIN files v ON v.path=l.video AND v.stamp=l.video_stamp AND v.kind='video'
 WHERE NOT EXISTS(SELECT 1 FROM dirty WHERE path IN (p.path,v.path))
 AND NOT EXISTS(SELECT 1 FROM moved WHERE instr(p.path,path||'/')=1 OR instr(v.path,path||'/')=1)
 ) `

func (c *catalog) queryPage(ctx context.Context, q url.Values, scope string, live bool, smart smartConfig) ([]file, error) {
	if smart.PauseBusy && smart.enabled() {
		c.smart.busyUntil.Store(time.Now().Add(3 * time.Second).UnixMilli())
	}
	limit, offset, e := page(q)
	if e != nil {
		return nil, e
	}
	order := "created"
	switch q.Get("sort") {
	case "", "created":
	case "modified", "size", "path":
		order = q.Get("sort")
	default:
		return nil, badQuery
	}
	dir := "DESC"
	switch q.Get("order") {
	case "", "desc":
	case "asc":
		dir = "ASC"
	default:
		return nil, badQuery
	}
	condition := "1=1"
	args := []any{}
	switch k := q.Get("kind"); k {
	case "", "all":
	case "photo", "video", "document", "other":
		condition += " AND kind=?"
		args = append(args, k)
	default:
		return nil, badQuery
	}
	folder := scope
	if sub := strings.Trim(q.Get("folder"), "/"); sub != "" {
		if !validRelative(sub) {
			return nil, badQuery
		}
		folder += sub + "/"
	}
	if folder != "" {
		cond, bounds := pathRange(folder)
		condition += " AND " + cond
		args = append(args, bounds...)
	}
	switch q.Get("recursive") {
	case "", "true":
	case "false":
		condition += " AND instr(substr(path,length(?)+1),'/')=0"
		args = append(args, folder)
	default:
		return nil, badQuery
	}
	term := strings.TrimSpace(q.Get("q"))
	if len(term) > 1024 || !utf8.ValidString(term) || strings.ContainsRune(term, 0) {
		return nil, badQuery
	}
	ranked := term != "" && (smart.Faces || smart.Places || smart.Description)
	if term != "" && !ranked {
		if scope == "" {
			condition += " AND instr(folded,?)>0"
		} else {
			condition += " AND instr(substr(folded,length(?)+1),?)>0"
			args = append(args, scope)
		}
		args = append(args, strings.ToLower(term))
	}
	column := "created"
	switch q.Get("time_field") {
	case "", "created":
	case "modified":
		column = "modified"
	case "filename":
		column = "filename_day(path)"
	default:
		return nil, badQuery
	}
	var since *time.Time
	for _, param := range []struct{ key, op string }{{"from", ">="}, {"until", "<"}} {
		if str := q.Get(param.key); str != "" {
			t, err := time.Parse(time.DateOnly, str)
			if err != nil && column != "filename_day(path)" {
				t, err = time.Parse(time.RFC3339, str)
			}
			if err != nil {
				return nil, badQuery
			}
			if param.key == "from" {
				since = &t
			} else if since != nil && !t.After(*since) {
				return nil, badQuery
			}
			condition += " AND " + column + param.op + "?"
			args = append(args, t.UnixMilli())
		}
	}
	filters, bind, err := smartFilters(q, scope, smart)
	if err != nil {
		return nil, err
	}
	condition += filters
	args = append(args, bind...)
	if ranked {
		args = append(args, descriptionCutoff)
	}
	args = append(args, limit, offset)
	fields := "path,kind,size,created,modified,stamp"
	projection := smartProjection(smart)
	if projection != "" {
		fields += ",thumb"
	}
	// A backend with its own access rules or explicit upload links needs
	// both directions to decide which clips it can safely collapse.
	unfiltered := filters == "" && (q.Get("kind") == "" || q.Get("kind") == "all") &&
		strings.TrimSpace(q.Get("q")) == "" && q.Get("from") == "" && q.Get("until") == ""
	companions := live && unfiltered && q.Get("companions") == "1"
	// Collapse before pagination, but enrich only the page. Joining every
	// skipped file to the entire pair set makes deep scrolling expensive.
	if live {
		if unfiltered && !companions {
			condition += " AND path NOT IN (SELECT video FROM pairs)"
		}
	}
	sorting := " ORDER BY " + order + " " + dir + ",path"
	query := "SELECT " + fields + " FROM files WHERE " + condition + sorting + " LIMIT ? OFFSET ?"
	if ranked {
		score, params := c.queryRank(ctx, term, scope, smart, false)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		args = append(params, args...)
		fields += ",relevance"
		sorting = " ORDER BY relevance DESC," + order + " " + dir + ",path"
		// Compute a score once per eligible row, before LIMIT and any Live
		// Photo joins. A word can match several sources but each path occurs once.
		query = "WITH scored AS MATERIALIZED (SELECT " + strings.TrimSuffix(fields, ",relevance") + "," + score + " AS relevance FROM files WHERE " + condition + ") SELECT " + fields + " FROM scored WHERE relevance>=?" + sorting + " LIMIT ? OFFSET ?"
	}
	if live {
		fields += ",coalesce(m.video,''),coalesce(m.bytes,0),coalesce(m.mtime,0)"
		join := " LEFT JOIN pairs m ON m.photo=f.path"
		if companions {
			fields += ",coalesce(s.photo,''),coalesce(s.still_bytes,0),coalesce(s.still_mtime,0)"
			join += " LEFT JOIN pairs s ON s.video=f.path"
		}
		query = pagePairs + "SELECT " + fields + " FROM (" + query + ") f" + join + sorting
	}
	if projection != "" {
		query = "SELECT f.*," + projection + " FROM (" + query + ") f"
		if smart.EXIF {
			query += " LEFT JOIN smart_exif e ON e.thumb=f.thumb"
		}
		query += sorting
	}
	// Resolve duration only on this page, and never across file versions.
	query = "SELECT f.*,CASE WHEN f.kind='video' THEN coalesce((SELECT d.duration_ms FROM video_durations d WHERE d.path=f.path AND d.stamp=f.stamp),0) ELSE 0 END FROM (" + query + ") f" + sorting
	rows, e := c.db.QueryContext(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []file{}
	for rows.Next() {
		var v file
		var motion, still motionFile
		columns := []any{&v.Path, &v.Kind, &v.Size, &v.Created, &v.Modified, &v.stamp}
		var data string
		if projection != "" {
			columns = append(columns, &v.thumb)
		}
		var relevance float64
		if ranked {
			columns = append(columns, &relevance)
		}
		if live {
			columns = append(columns, &motion.Path, &motion.Size, &motion.Modified)
		}
		if companions {
			columns = append(columns, &still.Path, &still.Size, &still.Modified)
		}
		if projection != "" {
			columns = append(columns, &data)
		}
		columns = append(columns, &v.DurationMS)
		if e := rows.Scan(columns...); e != nil {
			return nil, e
		}
		if data != "" {
			var info smartInfo
			if err := json.Unmarshal([]byte(data), &info); err != nil {
				return nil, err
			}
			if !info.empty() {
				v.Smart = &info
			}
		}
		v.thumb = ""
		if still.Path != "" && path.Dir(v.Path) == path.Dir(still.Path) {
			v.LiveStill = &still
		}
		if motion.Path != "" && path.Dir(v.Path) == path.Dir(motion.Path) {
			v.LiveVideo = &motion
		}
		if live && (strings.HasPrefix(v.Path, "Immich/") || strings.HasPrefix(v.Path, "iPhone/")) {
			v.LiveStamp = v.stamp
		}
		v.stamp = ""
		v.Path = strings.TrimPrefix(v.Path, scope)
		result = append(result, v)
	}
	return result, rows.Err()
}

type copies struct {
	Size  int64    `json:"bytes_each"`
	Extra int64    `json:"extra_logical_bytes"`
	Paths []string `json:"paths"`
}

func (c *catalog) duplicates(ctx context.Context, q url.Values) (any, error) {
	limit, offset, e := page(q)
	if e != nil {
		return nil, e
	}
	rows, e := c.db.QueryContext(ctx, `SELECT size, json_group_array(path ORDER BY path)
 FROM files WHERE duplicate=1 GROUP BY size,digest HAVING count(*)>1
 ORDER BY size*(count(*)-1) DESC,digest LIMIT ? OFFSET ?`, limit, offset)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []copies{}
	for rows.Next() {
		var group copies
		var paths string
		if e := rows.Scan(&group.Size, &paths); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(paths), &group.Paths); e != nil {
			return nil, e
		}
		group.Extra = group.Size * int64(len(group.Paths)-1)
		result = append(result, group)
	}
	return result, rows.Err()
}

func (c *catalog) handler(token string) http.Handler {
	return c.api(token, adminAPI{})
}

func (c *catalog) rootID() string { return fmt.Sprintf("%x", sha256.Sum256([]byte(c.root.Name()))) }

func (c *catalog) api(token string, admin adminAPI) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.URL.Path == "/v1/photo-search" {
			c.photoSearch(w, r, admin.photoToken)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/admin/") {
			admin.handle(c, w, r)
			return
		}
		ack := r.URL.Path == "/v1/thumbnails/ack" && r.Method == http.MethodPost
		exif := r.URL.Path == "/v1/thumbnails/exif" && r.Method == http.MethodPost
		frame := r.URL.Path == "/v1/thumbnails/frame" && r.Method == http.MethodPost
		if r.Method != http.MethodGet && !ack && !exif && !frame {
			w.Header().Set("Allow", "GET")
			http.Error(w, "read only", 405)
			return
		}
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if token == "" || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte("Bearer "+token), []byte(r.Header.Get("Authorization"))) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		timeout := 10 * time.Second
		if r.URL.Path == "/v1/thumbnails" {
			timeout = 70 * time.Second
		}
		ctx, cancel := context.WithTimeout(r.Context(), timeout)
		defer cancel()
		var out any
		var err error
		switch r.URL.Path {
		case "/v1/thumbnails":
			out, err = c.thumbs(ctx, r)
		case "/v1/thumbnails/frame":
			if !frame {
				w.Header().Set("Allow", "POST")
				w.WriteHeader(405)
				return
			}
			c.frameAPI(w, r.WithContext(ctx))
			return
		case "/v1/thumbnails/exif":
			if !exif {
				w.Header().Set("Allow", "POST")
				http.Error(w, "POST required", 405)
				return
			}
			c.exifAPI(w, r.WithContext(ctx))
			return
		case "/v1/thumbnails/ack":
			if !ack {
				w.Header().Set("Allow", "POST")
				http.Error(w, "POST required", 405)
				return
			}
			out, err = c.ack(ctx, r)
		case "/v1/directory-search":
			out, err = c.directorySearch(ctx, r.URL.Query())
		case "/v1/files":
			out, err = c.list(ctx, r.URL.Query())
		case "/v1/duplicates":
			out, err = c.duplicates(ctx, r.URL.Query())
		case "/v1/status":
			var raw string
			config := c.smartSettings()
			filters, _ := json.Marshal(map[string]bool{
				"description": config.Description, "person": config.Faces,
				"place": config.EXIF && config.Places, "similar": config.Similar,
			})
			err = c.db.QueryRowContext(ctx, `SELECT coalesce(json_set(report,'$.smart',json(?),'$.smart_filters',json(?)),'null') FROM library`, strconv.FormatBool(config.enabled()), string(filters)).Scan(&raw)
			out = json.RawMessage(raw)
		default:
			http.NotFound(w, r)
			return
		}
		if errors.Is(err, badQuery) {
			http.Error(w, err.Error(), 400)
			return
		}
		if err != nil {
			http.Error(w, "catalog unavailable", 503)
			return
		}
		w.Header().Set("X-Indexer-Root-SHA256", c.rootID())
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}
