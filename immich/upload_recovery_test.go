package main

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUploadReceiptRestartAndRecovery(t *testing.T) {
	p := newUploadPhone(t)
	data := phoneJPEG(t, 32)
	first := p.upload("IMG.jpg", data, 201)
	store := p.v.uploads
	stage, state := store.stage.Name(), store.state.Name()
	store.Close()
	restored, err := openUploads(store.catalog, stage, state)
	catalogMust(t, err)
	restored.available = store.available
	p.v.uploads = restored
	if again := p.upload("IMG.jpg", data, 200); first != again {
		t.Fatal("retry after restart")
	}
	// Simulate a crash after the final rename and before the receipt commit.
	_, err = restored.db.Exec("DELETE FROM receipts")
	catalogMust(t, err)
	if again := p.upload("IMG.jpg", data, 200); first != again {
		t.Fatal("existing file did not recover")
	}
	original := filepath.Join(p.root, filepath.FromSlash(first.Path))
	catalogMust(t, os.WriteFile(original, []byte("other contents"), 0600))
	p.send(formRequest(t, "IMG.jpg", data), p.cookie, 409)
	got, err := os.ReadFile(original)
	catalogMust(t, err)
	if string(got) != "other contents" {
		t.Fatal("changed file was overwritten")
	}
	catalogMust(t, os.Remove(original))
	p.upload("IMG.jpg", data, 201)
}

func TestSeparateAccountsAndChecksum(t *testing.T) {
	p := newUploadPhone(t)
	data := phoneJPEG(t, 17)
	a := p.upload("A.jpg", data, 201)
	other := syncViewer
	other.Email = mobileTestUser.Email
	res := p.send(formRequest(t, "A.jpg", data), p.login(other), 201)
	var dto struct{ ID string }
	catalogMust(t, json.Unmarshal(res, &dto))
	b, err := p.v.uploads.receipt(other.ID, dto.ID, "")
	catalogMust(t, err)
	if strings.Split(a.Path, "/")[1] == strings.Split(b.Path, "/")[1] || a.ID == b.ID {
		t.Fatal("shared folder or ID")
	}
	if a.checksumFor(mobileTestUser) != b.checksumFor(other) || a.checksumFor(other) == b.checksumFor(other) {
		t.Fatal("wrong duplicate scope")
	}
	p.index(a, b)
	catalogMust(t, os.WriteFile(filepath.Join(p.root, filepath.FromSlash(a.Path)), []byte("changed"), 0600))
	if _, err = p.v.db.Original(t.Context(), a); err == nil {
		t.Fatal("stale asset view")
	}
	if _, err = p.v.uploads.receipt(other.ID, a.ID, ""); err == nil {
		t.Fatal("other user got receipt")
	}
}

func TestUploadRefusesLinkedFolder(t *testing.T) {
	p := newUploadPhone(t)
	outside := t.TempDir()
	folder, err := p.v.uploads.folder(mobileTestUser)
	catalogMust(t, err)
	if err = os.Symlink(outside, filepath.Join(p.root, uploadDir, folder)); err != nil {
		t.Skip("symlinks unavailable")
	}
	p.send(formRequest(t, "foo.jpg", phoneJPEG(t, 7)), p.cookie, 503)
	entries, err := os.ReadDir(outside)
	catalogMust(t, err)
	if len(entries) != 0 {
		t.Fatal("wrote through link")
	}
}

func TestUploadLostSession(t *testing.T) {
	p := newUploadPhone(t)
	r := formRequest(t, "test.jpg", phoneJPEG(t, 110))
	p.v.uploads.available = func(*os.File) (uint64, error) {
		delete(p.v.auth.active, sha256.Sum256([]byte(p.cookie.Value)))
		return 100 << 30, nil
	}
	p.send(r, p.cookie, 401)
}
