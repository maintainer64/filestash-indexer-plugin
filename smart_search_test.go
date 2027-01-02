package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func smartSearchFixture(t *testing.T) (*catalog, string) {
	t.Helper()
	c, root, state := fixture(t)
	must(t, c.setSmartSettings(smartConfig{Faces: true, EXIF: true, Description: true, Places: true, Similar: true, IntervalMS: 2000, IdleMinutes: 5}))
	for _, path := range []string{"Shared/a.jpg", "Shared/b.jpg", "Shared/c.jpg", "Shared2/hidden.jpg"} {
		put(t, root, path, path)
	}
	_, err := c.scan(t.Context())
	must(t, err)
	_, err = c.db.Exec(`
        INSERT INTO smart_people(id,name,ignored) VALUES (1,'Anna',0),(2,'Ignored',1),(3,'Outside',0);
        INSERT INTO smart_faces(thumb,n,person,vector) SELECT thumb,0,CASE WHEN path='Shared2/hidden.jpg' THEN 3 ELSE 1 END,x'01' FROM files;
        INSERT INTO smart_faces(thumb,n,person,vector) SELECT thumb,1,2,x'02' FROM files;
        INSERT INTO smart_exif(thumb,taken,camera,lat,lon,altitude,city,country,city_aliases)
          SELECT thumb,'2026-08-21T12:00:00','Phone',0,28,42,'Istanbul','TR','Стамбул' FROM files;
        INSERT INTO smart_hash(thumb,hash)
          SELECT thumb,CASE WHEN path='Shared/b.jpg' THEN -1 WHEN path='Shared/c.jpg' THEN 255 ELSE 0 END FROM files;
    `)
	must(t, err)
	return c, state
}

func TestSmartSearchPage(t *testing.T) {
	c, _ := smartSearchFixture(t)
	for _, test := range []struct{ query, expected string }{
		{"q=ANN&person=1&place=СТАМБУЛ&offset=1&limit=1", "Shared/b.jpg"},
		{"q=SHARED/C.JPG&place=TR", "Shared/c.jpg"},
		{"place=Турция&limit=1", "Shared/a.jpg"},
		{"person_name=aNN&limit=1", "Shared/a.jpg"},
		{"person=1&person_name=Ignored", ""},
		{"person_name=outside", ""},
		{"place=TR&limit=1", "Shared/a.jpg"},
		{"similar=Shared/a.jpg", "Shared/c.jpg"},
		{"similar=Shared/missing.jpg", ""},
		{"person=2", ""},
		{"q=anna&place=RU", ""},
	} {
		q, err := url.ParseQuery("folder=Shared&sort=path&order=asc&" + test.query)
		must(t, err)
		rows, err := c.list(t.Context(), q)
		must(t, err)
		got := rows.([]file)
		if test.expected == "" && len(got) == 0 {
			continue
		}
		if len(got) != 1 || got[0].Path != test.expected {
			t.Fatalf("%s => %+v", test.query, got)
		}
		m := got[0].Smart
		if m == nil || len(m.People) != 1 || m.People[0].Name != "Anna" || m.Lat == nil || *m.Lat != 0 || m.City != "Istanbul" || !m.Similar || m.Country != "TR" {
			t.Fatalf("incomplete page metadata: %+v", m)
		}
	}
	for _, params := range []string{"q=Стамбул&folder=Shared&limit=1", "companions=1&limit=1"} {
		if got := liveFiles(t, c, params); len(got) != 1 || got[0].Smart == nil {
			t.Fatalf("live search lost metadata: %+v", got)
		}
	}
	for _, q := range []string{"q=%00", "q=%FF", "person=-1", "person=0", "person=1&person=2", "person=9007199254740992", "place=%00", "similar=../hidden.jpg", "similar=/Shared/a.jpg", "q=" + strings.Repeat("а", 513)} {
		params, err := url.ParseQuery(q)
		must(t, err)
		if _, err = c.list(t.Context(), params); !errors.Is(err, badQuery) {
			t.Fatalf("accepted %s", q)
		}
	}
	// Known moves must block both returned annotations and similarity probes.
	must(t, c.enqueue(t.Context(), []notification{{"Shared", true}}, time.Now()))
	for _, q := range []url.Values{
		{"folder": {"Shared"}, "q": {"Anna"}},
		{"folder": {"Shared"}, "q": {"Стамбул"}},
		{"similar": {"Shared/a.jpg"}},
	} {
		rows, err := c.list(t.Context(), q)
		must(t, err)
		if len(rows.([]file)) != 0 {
			t.Fatal("matched stale metadata")
		}
	}
	rows, err := c.list(t.Context(), url.Values{"folder": {"Shared"}})
	must(t, err)
	if got := rows.([]file); len(got) != 3 || got[0].Smart != nil {
		t.Fatal("exposed stale metadata on ordinary page")
	}
}

func TestSmartMCPScopes(t *testing.T) {
	c, _ := smartSearchFixture(t)
	reader := mcpReader{catalog: c}
	g := mcpGrant{Name: "search", Folder: "Shared", Expires: time.Now().Add(time.Hour).Unix(), Originals: true, Previews: true}
	// Reading originals and previews never implies any smart permission.
	token, err := issueMCP(t.Context(), c.db, g, "")
	must(t, err)
	grant, err := c.authenticateMCP(t.Context(), token)
	must(t, err)
	if grant != g {
		t.Fatal("unexpected permissions")
	}
	id := int64(1)
	run := func(grant mcpGrant, in searchInput) (fileResult, error) {
		ctx := context.WithValue(t.Context(), grantContextKey{}, grant)
		_, result, err := reader.search(ctx, nil, in)
		return result, err
	}
	for _, folder := range []string{"Shared", "."} {
		grant.Folder = folder
		result, err := run(grant, searchInput{})
		must(t, err)
		if len(result.Files) == 0 || result.Files[0].Smart != nil {
			t.Fatal("smart data leaked to an existing credential")
		}
		for _, term := range []string{"Anna", "#1", "Стамбул"} {
			got, err := run(grant, searchInput{Q: term})
			must(t, err)
			if len(got.Files) != 0 {
				t.Fatalf("ungranted query %q returned matches in %s", term, folder)
			}
		}
		for _, in := range []searchInput{{Person: &id}, {PersonName: "anna"}, {Place: "TR"}, {Similar: "a.jpg"}} {
			if _, err := run(grant, in); !errors.Is(err, badQuery) {
				t.Fatalf("unauthorized filter allowed: %+v", in)
			}
		}
	}
	grant = g
	grant.Faces = true
	result, err := run(grant, searchInput{Person: &id})
	must(t, err)
	if len(result.Files) != 3 {
		t.Fatal("incorrect scope")
	}
	for _, row := range result.Files {
		if row.Smart == nil || len(row.Smart.People) != 1 || row.Smart.People[0].Name != "Anna" || row.Smart.Taken != "" || row.Smart.Lat != nil || row.Smart.Similar {
			t.Fatalf("faces leaked other metadata: %+v", row.Smart)
		}
	}
	grant = g
	grant.Locations = true
	result, err = run(grant, searchInput{Place: "istanbul"})
	must(t, err)
	if len(result.Files) != 3 || result.Files[0].Smart == nil || result.Files[0].Smart.Lat == nil || len(result.Files[0].Smart.People) > 0 || result.Files[0].Smart.Similar {
		t.Fatalf("incomplete location isolation: %+v", result)
	}
	grant = g
	grant.Semantic = true
	result, err = run(grant, searchInput{Similar: "a.jpg"})
	must(t, err)
	if len(result.Files) != 1 || result.Files[0].Path != "c.jpg" || result.Files[0].Smart == nil || !result.Files[0].Smart.Similar || result.Files[0].Smart.Lat != nil || len(result.Files[0].Smart.People) > 0 {
		t.Fatal("similarity filter scope")
	}
	result, err = run(grant, searchInput{Similar: "Shared2/hidden.jpg"})
	must(t, err)
	if len(result.Files) != 0 {
		t.Fatal("similarity reference escaped folder")
	}
	cfg := c.smartSettings()
	cfg.Similar = false
	must(t, c.setSmartSettings(cfg))
	if _, err := run(grant, searchInput{Similar: "a.jpg"}); !errors.Is(err, badQuery) {
		t.Fatal("disabled similarity filter accepted")
	}
	// Without similarity, both the description module and the token grant are required.
	for _, tc := range []struct{ description, authorized, want bool }{
		{true, true, true}, {true, false, false}, {false, true, false},
	} {
		cfg.Description = tc.description
		must(t, c.setSmartSettings(cfg))
		grant.Semantic = tc.authorized
		ctx := context.WithValue(t.Context(), grantContextKey{}, grant)
		_, status, err := reader.status(ctx, nil, struct{}{})
		must(t, err)
		if status.Semantic != tc.want {
			t.Fatalf("description=%v, grant=%v, semantic_enabled=%v", tc.description, tc.authorized, status.Semantic)
		}
	}
	result, err = run(grant, searchInput{Q: ".jpg", Sort: "path", Order: "asc", Limit: 1})
	must(t, err)
	if len(result.Files) != 1 || result.Next != 1 || result.Files[0].Path != "a.jpg" || result.Files[0].Smart != nil {
		t.Fatalf("path pagination exposed disabled metadata: %+v", result)
	}
}

func TestSmartHTTPStatusAndGrant(t *testing.T) {
	c, _ := smartSearchFixture(t)
	h := c.api("feed", adminAPI{token: "admin"})
	send := func(method, path, token, data string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != status {
			t.Fatalf("%s returned %d", path, resp.Code)
		}
		return resp.Body.Bytes()
	}
	send("GET", "/v1/thumbnails/exif", "feed", "", 405)
	send("GET", "/v1/files?smart=dog", "feed", "", 400)
	send("GET", "/v1/files?q=Anna&smart=dog", "feed", "", 400)
	send("POST", "/v1/thumbnails/exif", "admin", "{}", 401)
	send("POST", "/v1/thumbnails/exif", "", "{}", 401)
	var status struct {
		Smart   bool            `json:"smart"`
		Filters map[string]bool `json:"smart_filters"`
	}
	must(t, json.Unmarshal(send("GET", "/v1/status", "feed", "", 200), &status))
	if !status.Smart || status.Filters["smart"] || !status.Filters["description"] || !status.Filters["place"] || !status.Filters["similar"] || !status.Filters["person"] {
		t.Fatalf("unexpected search flags: %+v", status)
	}
	for _, bad := range []string{`"faces":true,"faces":false`, `"locations":null`, `"semantic":1`} {
		send("POST", "/v1/admin/mcp", "admin", `{"action":"issue","name":"a","folder":".",`+bad+`}`, 400)
	}
	body := send("POST", "/v1/admin/mcp", "admin", `{"action":"issue","name":"new","folder":"Shared","faces":true,"locations":true,"semantic":true}`, 200)
	var response struct {
		Token string `json:"token"`
	}
	must(t, json.Unmarshal(body, &response))
	grant, err := c.authenticateMCP(t.Context(), response.Token)
	must(t, err)
	if !grant.Faces || !grant.Locations || !grant.Semantic || grant.Previews || grant.Originals {
		t.Fatal("new scopes changed legacy rights")
	}
}

func TestSmartMCPTransport(t *testing.T) {
	c, state := smartSearchFixture(t)
	must(t, runMCPCommand([]string{"issue", "--state", state, "--name", "smart", "--folder", "Shared", "--faces", "--locations", "--semantic"}, io.Discard))
	token, err := os.ReadFile(filepath.Join(state, "mcp-smart.token"))
	must(t, err)
	server := httptest.NewServer(mcpReader{catalog: c}.handler())
	defer server.Close()
	client := connectMCP(t, server.URL+"/mcp", string(token))
	listed, err := client.ListTools(t.Context(), nil)
	must(t, err)
	found := false
	for _, tool := range listed.Tools {
		if tool.Name != "search_files" {
			continue
		}
		found = true
		data, err := json.Marshal(tool.InputSchema)
		must(t, err)
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		must(t, json.Unmarshal(data, &schema))
		if schema.Properties["q"] == nil || schema.Properties["smart"] != nil {
			t.Fatalf("unexpected search_files input schema: %s", data)
		}
	}
	if !found {
		t.Fatal("missing search_files tool")
	}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "search_files", Arguments: map[string]any{
		"person": 1, "person_name": "ANNA", "q": "c.JPG", "similar": "a.jpg", "place": "Стамбул",
	}})
	must(t, err)
	data, err := json.Marshal(result.StructuredContent)
	must(t, err)
	var response fileResult
	must(t, json.Unmarshal(data, &response))
	if result.IsError || len(response.Files) != 1 || response.Files[0].Path != "c.jpg" || response.Files[0].Smart == nil {
		t.Fatalf("unexpected result from MCP %+v", result.Content)
	}
	s := response.Files[0].Smart
	if s.Lat == nil || *s.Lat != 0 || len(s.People) != 1 || s.People[0].Name != "Anna" || !s.Similar {
		t.Fatalf("incomplete smart results %+v", s)
	}
}
