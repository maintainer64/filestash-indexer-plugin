package main

import (
	"os"
	"testing"
)

func TestCatalogPinsOriginalAgainstWriters(t *testing.T) {
	f := newCatalogFixture(t)
	name := f.indexOriginal()
	r := f.reader()
	a := f.first(r)
	src, err := r.Original(t.Context(), a)
	catalogMust(t, err)
	defer src.Close()
	if writer, err := os.OpenFile(name, os.O_WRONLY, 0); err == nil {
		writer.Close()
		t.Fatal("writer opened during stream")
	}
	if alias, err := catalogOpen(r.root, "ALBUM/1.jpg"); err == nil {
		alias.Close()
		t.Fatal("accepted case alias")
	}
	catalogMust(t, src.Close())
	writer, err := os.OpenFile(name, os.O_WRONLY, 0)
	catalogMust(t, err)
	defer writer.Close()
	if stale, err := r.Original(t.Context(), a); err == nil {
		stale.Close()
		t.Fatal("opened file with active writer")
	}
}
