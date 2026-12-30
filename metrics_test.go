package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetricsAreAggregateOnly(t *testing.T) {
	c, root, _ := fixture(t)
	put(t, root, "private/name1.jpg", "sample")
	put(t, root, "private/name2.mov", "sample")
	_, err := c.scan(t.Context())
	must(t, err)
	c.observed.running.Store(true)
	r := httptest.NewRequest("GET", "/metrics", nil)
	w := httptest.NewRecorder()
	c.metrics(w, r)
	b := w.Body.String()
	for _, s := range []string{"library_files 2\n", "library_bytes{kind=\"photo\"} 6\n", "library_files_by_kind{kind=\"video\"} 1\n", "library_bytes{kind=\"other\"} 0\n", "library_duplicate_groups 1\n", "library_duplicate_extra_bytes 6\n", "library_scan_running 1\n", "library_scan_duration_seconds "} {
		if !strings.Contains(b, s) {
			t.Fatalf("missing %s in %s", s, b)
		}
	}
	if strings.Contains(b, "private") || strings.Contains(b, "sample") || strings.Contains(b, "name1") {
		t.Fatal("data leaked")
	}
	w = httptest.NewRecorder()
	c.handler("secret").ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	c.metrics(w, httptest.NewRequest("GET", "/v1/files", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
