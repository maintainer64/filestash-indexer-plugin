package main

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestUnifiedSearch(t *testing.T) {
	c, _ := smartSearchFixture(t)
	ctx := t.Context()
	_, err := c.db.Exec("INSERT INTO smart_boxes SELECT thumb,0,'[0.1,0.2,0.4,0.3]' FROM files WHERE path='Shared/a.jpg'")
	must(t, err)
	for _, tt := range []struct {
		q    string
		want string
	}{
		{"q=Ann", "Shared/a.jpg,Shared/b.jpg,Shared/c.jpg"},
		{"q=Стамбул&live=1&offset=1&limit=1", "Shared/b.jpg"},
		{"q=%231&live=1&limit=1", "Shared/a.jpg"},
		{"q=Anna&similar=Shared/a.jpg", "Shared/c.jpg"},
		{"q=Anna&place=RU", ""},
		{"q=%232", ""},
		{"q=1", ""},
		{"q=Истанбул", ""},
		{"q=СТАМБУЛ&limit=1", "Shared/a.jpg"},
		{"q=TR&limit=1", "Shared/a.jpg"},
		{"q=Ignored", ""},
		{"q=Outside", ""},
		{"q=C.jpg", "Shared/c.jpg"},
		{"q=а+б+в+г+д+е+ж+з+к", ""},
		{"q=Anna&kind=video", ""},
		{"q=Стамбул&from=2100-01-01", ""},
	} {
		values, err := url.ParseQuery("sort=path&order=asc&folder=Shared&" + tt.q)
		must(t, err)
		data, err := c.list(ctx, values)
		must(t, err)
		var paths []string
		for _, v := range data.([]file) {
			paths = append(paths, v.Path)
			if v.Path == "Shared/a.jpg" && (v.Smart == nil || len(v.Smart.People) != 1 || len(v.Smart.People[0].Box) != 4) {
				t.Fatal("no portrait box")
			}
		}
		if strings.Join(paths, ",") != tt.want {
			t.Fatalf("%s got %v expected %s", tt.q, paths, tt.want)
		}
	}
	q := url.Values{"q": {"Anna"}, "recursive": {"true"}, "folder": {"Shared"}}
	if data, err := c.directorySearch(ctx, q); err != nil || len(data.([]file)) != 3 {
		t.Fatal(data, err)
	}
	// A path match outranks a person match and appears only once.
	_, err = c.db.Exec("UPDATE files SET path='Shared/zz-Anna.jpg',folded='shared/zz-anna.jpg' WHERE path='Shared/c.jpg'")
	must(t, err)
	q.Set("order", "asc")
	q.Set("sort", "path")
	data, err := c.list(ctx, q)
	must(t, err)
	if len(data.([]file)) != 3 || data.([]file)[0].Path != "Shared/zz-Anna.jpg" {
		t.Fatal(data)
	}
	must(t, c.enqueue(ctx, []notification{{"Shared", true}}, time.Now()))
	data, err = c.list(ctx, q)
	must(t, err)
	if len(data.([]file)) != 1 || data.([]file)[0].Smart != nil {
		t.Fatal("dirty metadata")
	}
}

func TestUnifiedGrantAndScope(t *testing.T) {
	c, _ := smartSearchFixture(t)
	_, err := c.db.Exec("INSERT INTO smart_boxes SELECT thumb,0,'[0.1,0.2,0.4,0.3]' FROM files")
	must(t, err)
	for _, tt := range []struct {
		grant mcpGrant
		term  string
		count int
	}{
		{mcpGrant{}, "Anna", 0}, {mcpGrant{}, "Стамбул", 0}, {mcpGrant{}, "C.jpg", 1},
		{mcpGrant{Semantic: true}, "Shared", 0}, {mcpGrant{Semantic: true}, "Anna", 0},
		{mcpGrant{Semantic: true}, "Стамбул", 0}, {mcpGrant{Semantic: true}, ".jpg", 3},
		{mcpGrant{Faces: true}, "Anna", 3}, {mcpGrant{Faces: true}, "#1", 3},
		{mcpGrant{Faces: true}, "#2", 0}, {mcpGrant{Faces: true}, "Outside", 0},
		{mcpGrant{Faces: true}, "Istanbul", 0},
		{mcpGrant{Locations: true}, "Istanbul", 3}, {mcpGrant{Locations: true}, "#1", 0},
	} {
		ctx := context.WithValue(t.Context(), grantContextKey{}, tt.grant)
		got, err := c.filePage(ctx, url.Values{"q": {tt.term}}, "Shared/")
		must(t, err)
		if len(got) != tt.count {
			t.Fatalf("grant=%+v, q=%q got %d, want %d", tt.grant, tt.term, len(got), tt.count)
		}
		for _, r := range got {
			if r.Smart != nil {
				for _, p := range r.Smart.People {
					if len(p.Box) != 0 {
						t.Fatal("box leaked")
					}
				}
			}
		}
	}
	must(t, c.saveSettings(t.Context(), indexOptions{Folders: []string{"Shared"}, CacheGiB: 5}))
	_, err = c.scan(t.Context())
	must(t, err)
	for _, p := range []string{"", "Shared2", "../Shared", "Shared"} {
		q := url.Values{"q": {"a"}, "recursive": {"true"}, "folder": {p}}
		_, err = c.directorySearch(t.Context(), q)
		if (p == "Shared") != (err == nil) {
			t.Fatal(p, err)
		}
	}
}

func TestUnifiedSearchWithoutAnalysis(t *testing.T) {
	c, _ := smartSearchFixture(t)
	must(t, c.setSmartSettings(smartConfig{IntervalMS: 2000, IdleMinutes: 5}))
	for _, tc := range []struct{ term, path string }{
		{"Anna", ""}, {"#1", ""}, {"Стамбул", ""}, {"Shared/B.JPG", "Shared/b.jpg"},
	} {
		result, err := c.list(t.Context(), url.Values{"q": {tc.term}})
		must(t, err)
		files := result.([]file)
		if tc.path == "" && len(files) == 0 {
			continue
		}
		if len(files) != 1 || files[0].Path != tc.path || files[0].Smart != nil {
			t.Fatalf("search without analysis: %q returned %+v", tc.term, files)
		}
	}
}

func TestDescribeQuery(t *testing.T) {
	for _, term := range []string{"кот", "海边日落", "summer sky", strings.Repeat("я", 256)} {
		if !describeQuery(term) {
			t.Fatalf("skipped description %q", term)
		}
	}
	for _, term := range []string{"", "a2б", "2026", "file.jpg", "path/file", `path\file`, "#Anna", strings.Repeat("я", 257)} {
		if describeQuery(term) {
			t.Fatalf("unexpected description %q", term)
		}
	}
}

func TestDescriptionRuntime(t *testing.T) {
	dir := os.Getenv("INDEXER_SMART_TEST_DIR")
	if dir == "" {
		t.Skip("requires Windows ONNX Runtime")
	}
	c, _ := smartSearchFixture(t)
	c.smartDir = dir
	var err error
	c.smart.cache, err = os.OpenRoot(t.TempDir())
	must(t, err)
	defer c.smart.cache.Close()
	stop := c.startSmart(t.Context())
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	text := "люди на берегу вечером"
	v := c.textEmbedding(ctx, text)
	if len(v) != textOutputSize*4 {
		t.Fatal("no vector")
	}
	_, err = c.db.Exec("INSERT INTO search_vectors SELECT thumb,? FROM files WHERE path LIKE '%/a.jpg' OR path LIKE '%hidden%'", v)
	must(t, err)
	q := url.Values{"q": {text}, "folder": {"Shared"}, "live": {"1"}}
	data, err := c.list(ctx, q)
	must(t, err)
	if len(data.([]file)) != 1 || data.([]file)[0].Path != "Shared/a.jpg" {
		t.Fatal(data)
	}
	q.Del("folder")
	for _, g := range []bool{false, true} {
		got, err := c.filePage(context.WithValue(ctx, grantContextKey{}, mcpGrant{Semantic: g}), q, "Shared/")
		must(t, err)
		if (g && (len(got) != 1 || got[0].Path != "a.jpg")) || (!g && len(got) != 0) {
			t.Fatal("scope or permissions", g, len(got))
		}
	}
}

// The people view may be used without selecting a specific person. Hidden,
// stale or unauthorized faces must not make a photograph match.
func TestPeopleView(t *testing.T) {
	c, _ := smartSearchFixture(t)
	ctx := t.Context()
	for _, s := range []string{"people=", "people=0", "people=1&people=1", "people=2"} {
		q, err := url.ParseQuery(s)
		must(t, err)
		if _, err := c.list(ctx, q); err != badQuery {
			t.Fatalf("accepted %q: %v", s, err)
		}
	}
	q := url.Values{"people": {"1"}, "kind": {"photo"}, "folder": {"Shared"}, "live": {"1"}}
	check := func(want int) {
		t.Helper()
		got, err := c.list(ctx, q)
		must(t, err)
		if len(got.([]file)) != want {
			t.Fatal(got)
		}
	}
	check(3)
	q.Set("person", "2")
	check(0)
	q.Set("person", "1")
	check(3)
	q.Del("person")
	must(t, c.enqueue(ctx, []notification{{"Shared/b.jpg", false}}, time.Now()))
	check(2)
	_, err := c.db.Exec("UPDATE smart_people SET ignored=1 WHERE id=1")
	must(t, err)
	check(0)
	cfg := c.smartSettings()
	cfg.Faces = false
	must(t, c.setSmartSettings(cfg))
	if _, err := c.list(ctx, q); err != badQuery {
		t.Fatal("people filter active without access")
	}
}

func TestScoreRuntimeIndependent(t *testing.T) {
	c, _ := smartSearchFixture(t)
	a, b := make([]float32, textOutputSize), make([]float32, textOutputSize)
	a[0] = 1
	b[1] = 1
	var equal, orthogonal float64
	var wrongSize, absent bool
	must(t, c.db.QueryRow("SELECT clip_score(?1,?1),clip_score(?1,?2),clip_score(?1,x'') IS NULL,clip_score(?1,NULL) IS NULL", packVector(a), packVector(b)).Scan(&equal, &orthogonal, &wrongSize, &absent))
	if equal != 1 || orthogonal != 0 || !wrongSize || !absent {
		t.Fatal(equal, orthogonal, wrongSize, absent)
	}
}
