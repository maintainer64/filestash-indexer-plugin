package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type searchInput struct {
	Smart      string `json:"smart,omitempty" jsonschema:"All tag keywords in Russian. Requires semantic permission. Up to 8 words."`
	PersonName string `json:"person_name,omitempty" jsonschema:"Case-insensitive substring of an assigned person name. Requires faces permission."`
	Person     *int64 `json:"person,omitempty" jsonschema:"Visible person group ID from a search result. Requires faces permission."`
	Place      string `json:"place,omitempty" jsonschema:"City substring or country code. Requires locations permission."`
	Similar    string `json:"similar,omitempty" jsonschema:"Find near matches for a relative photo path with smart.similar. Requires semantic permission."`
	Folder     string `json:"folder,omitempty" jsonschema:"Optional relative folder using forward slashes. Exact case."`
	Q          string `json:"q,omitempty" jsonschema:"Case-insensitive path substring, e.g. 2026-09-."`
	Kind       string `json:"kind,omitempty" jsonschema:"photo, video, document, other or all."`
	Sort       string `json:"sort,omitempty" jsonschema:"created (default), modified, path or size."`
	Order      string `json:"order,omitempty" jsonschema:"desc (default) or asc."`
	TimeField  string `json:"time_field,omitempty" jsonschema:"created (default), modified, or filename for a YYYY-MM-DD prefix. For filename, use date-only bounds."`
	From       string `json:"from,omitempty" jsonschema:"Inclusive date YYYY-MM-DD in UTC or RFC3339 timestamp."`
	Until      string `json:"until,omitempty" jsonschema:"Exclusive date YYYY-MM-DD in UTC or RFC3339 timestamp."`
	DirectOnly bool   `json:"direct_only,omitempty" jsonschema:"Skip subfolders."`
	Limit      int    `json:"limit,omitempty" jsonschema:"1 to 100, default 25."`
	Offset     int    `json:"offset,omitempty" jsonschema:"Number to skip, default 0."`
}
type fileResult struct {
	Files []file `json:"files"`
	Next  int    `json:"next_offset,omitempty"`
}

func (r mcpReader) search(ctx context.Context, _ *mcp.CallToolRequest, in searchInput) (*mcp.CallToolResult, fileResult, error) {
	var result fileResult
	base, err := grantedPrefix(ctx)
	if err != nil {
		return nil, result, err
	}
	if in.Limit == 0 {
		in.Limit = 25
	}
	if in.Limit < 1 || in.Limit > 100 || in.Offset < 0 || in.Offset > 1<<31 || len(in.Q) > 1024 || (in.Folder != "" && !validRelative(in.Folder)) {
		return nil, result, badQuery
	}
	q := url.Values{
		"folder": {in.Folder}, "q": {in.Q}, "kind": {in.Kind}, "sort": {in.Sort}, "order": {in.Order},
		"time_field": {in.TimeField}, "from": {in.From}, "until": {in.Until},
		"recursive": {strconv.FormatBool(!in.DirectOnly)}, "limit": {strconv.Itoa(in.Limit + 1)}, "offset": {strconv.Itoa(in.Offset)},
	}
	if in.Smart != "" {
		q.Set("smart", in.Smart)
	}
	if in.PersonName != "" {
		q.Set("person_name", in.PersonName)
	}
	if in.Person != nil {
		q.Set("person", strconv.FormatInt(*in.Person, 10))
	}
	if in.Place != "" {
		q.Set("place", in.Place)
	}
	if in.Similar != "" {
		q.Set("similar", in.Similar)
	}
	items, err := r.catalog.filePage(ctx, q, base)
	if err != nil {
		if errors.Is(err, badQuery) {
			return nil, result, badQuery
		}
		return nil, result, mcpUnavailable
	}
	if len(items) > in.Limit {
		items = items[:in.Limit]
		result.Next = in.Offset + in.Limit
	}
	result.Files = items
	return nil, result, nil
}

type duplicateInput struct {
	Folder string `json:"folder,omitempty" jsonschema:"Optional relative subtree with exact case."`
	Limit  int    `json:"limit,omitempty" jsonschema:"1 to 20 groups, default 10."`
	Offset int    `json:"offset,omitempty" jsonschema:"Number of groups to skip."`
}
type duplicateResult struct {
	Groups []duplicateGroup `json:"groups"`
	Next   int              `json:"next_offset,omitempty"`
}
type duplicateGroup struct {
	Count     int64    `json:"count"`
	BytesEach int64    `json:"bytes_each"`
	Extra     int64    `json:"extra_logical_bytes"`
	Paths     []string `json:"paths"`
}

func (r mcpReader) copies(ctx context.Context, _ *mcp.CallToolRequest, in duplicateInput) (*mcp.CallToolResult, duplicateResult, error) {
	result := duplicateResult{Groups: []duplicateGroup{}}
	base, err := grantedPrefix(ctx)
	if err != nil {
		return nil, result, err
	}
	if in.Limit == 0 {
		in.Limit = 10
	}
	if in.Limit < 1 || in.Limit > 20 || in.Offset < 0 || in.Offset > 1<<31 {
		return nil, result, badQuery
	}
	folder := base
	if in.Folder != "" {
		if !validRelative(in.Folder) {
			return nil, result, badQuery
		}
		folder += in.Folder + "/"
	}
	cond, bounds := pathRange(folder)
	// Restrict BEFORE grouping. Even the existence of another copy elsewhere
	// and the volume reclaimable outside this subtree must remain private.
	rows, err := r.catalog.db.QueryContext(ctx, `WITH scoped AS (
 SELECT size,digest,path,row_number() OVER (PARTITION BY size,digest ORDER BY path) rn
 FROM files WHERE duplicate=1 AND `+cond+`)
 SELECT size,count(*),json_group_array(path ORDER BY path) FILTER(WHERE rn<=40)
 FROM scoped GROUP BY size,digest HAVING count(*)>1
 ORDER BY size*(count(*)-1) DESC,digest LIMIT ? OFFSET ?`, append(bounds, in.Limit+1, in.Offset)...)
	if err != nil {
		return nil, result, mcpUnavailable
	}
	defer rows.Close()
	for rows.Next() {
		if len(result.Groups) == in.Limit {
			result.Next = in.Offset + in.Limit
			break
		}
		var g duplicateGroup
		var paths string
		if rows.Scan(&g.BytesEach, &g.Count, &paths) != nil || json.Unmarshal([]byte(paths), &g.Paths) != nil {
			return nil, result, mcpUnavailable
		}
		for i, p := range g.Paths {
			g.Paths[i] = strings.TrimPrefix(p, base)
		}
		g.Extra = (g.Count - 1) * g.BytesEach
		result.Groups = append(result.Groups, g)
	}
	if rows.Err() != nil {
		return nil, result, mcpUnavailable
	}
	return nil, result, nil
}

type scopeStats struct {
	Faces     bool  `json:"faces_enabled"`
	Locations bool  `json:"locations_enabled"`
	Semantic  bool  `json:"semantic_enabled"`
	Indexed   bool  `json:"indexed"`
	Watching  bool  `json:"watching"`
	Files     int64 `json:"files"`
	Bytes     int64 `json:"bytes"`
	Pending   int64 `json:"pending_paths"`
	Previews  bool  `json:"previews_enabled"`
	Originals bool  `json:"originals_enabled"`
	Expires   int64 `json:"expires_unix"`
}

func (r mcpReader) status(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, scopeStats, error) {
	var result scopeStats
	base, err := grantedPrefix(ctx)
	if err != nil {
		return nil, result, err
	}
	cond, bounds := pathRange(base)
	grant := ctx.Value(grantContextKey{}).(mcpGrant)
	result.Previews = r.cache != nil && grant.Previews
	result.Originals = grant.Originals
	allowed := smartForGrant(r.catalog.smartSettings(), grant)
	result.Faces = allowed.Faces
	result.Locations = allowed.EXIF
	result.Semantic = allowed.Semantic || allowed.Objects || allowed.Similar
	result.Expires = grant.Expires
	result.Watching = r.catalog.observed.watching.Load()
	err = r.catalog.db.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(size),0),
 (SELECT report IS NOT NULL FROM library WHERE id=1),
 (SELECT count(*) FROM dirty WHERE `+cond+`)
 FROM files WHERE `+cond, append(bounds, bounds...)...).Scan(&result.Files, &result.Bytes, &result.Indexed, &result.Pending)
	if err != nil {
		return nil, result, mcpUnavailable
	}
	return nil, result, nil
}
