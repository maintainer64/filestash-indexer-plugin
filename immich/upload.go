package main

import (
	"errors"
	"net/http"
	"os"
	"time"
)

const maxUpload = int64(8 << 30)
const maxEnvelope = maxUpload + (1 << 20)

func (v *viewServer) upload(w http.ResponseWriter, r *http.Request, session *session, revision int64, origin string) {
	// iOS uses a native cookie jar. Refuse cross-site browser submissions.
	if from := r.Header.Get("Origin"); from != "" && from != origin {
		reject(w, 403)
		return
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		reject(w, 403)
		return
	}
	if r.ContentLength > maxEnvelope {
		reject(w, 413)
		return
	}
	s := v.uploads
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		w.Header().Set("Retry-After", "5")
		reject(w, 429)
		return
	}
	if s.inScope(r.Context()) != nil {
		reject(w, 503)
		return
	}
	// Keep ten GiB free even if all three iOS workers have large uploads.
	free, err := s.available(s.stage)
	if err != nil || free < uint64(10<<30)+uint64(cap(s.slots))*uint64(maxUpload) {
		reject(w, 507)
		return
	}
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(2 * time.Hour))
	_ = controller.SetWriteDeadline(time.Now().Add(2*time.Hour + time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, maxEnvelope)
	tmp, err := os.OpenFile(s.stage.Name()+string(os.PathSeparator)+"iv-"+randomValue()+".part", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		reject(w, 503)
		return
	}
	defer func() { tmp.Close(); os.Remove(tmp.Name()) }()
	form, code := parseUpload(r, tmp, maxUpload)
	if code != 0 {
		reject(w, code)
		return
	}
	if form.Created.Year() < 1700 || form.Modified.Year() < 1700 || form.Created.Year() > 2200 || form.Modified.Year() > 2200 {
		reject(w, 400)
		return
	}
	// Expiration or logout during a long upload prevents publication.
	if v.auth.lookup(r, false) != session {
		reject(w, 401)
		return
	}
	asset, duplicate, err := s.commit(r.Context(), session.u, tmp, form, revision)
	switch {
	case errors.Is(err, os.ErrInvalid):
		reject(w, 400)
		return
	case errors.Is(err, errModeChanged), errors.Is(err, os.ErrExist):
		reject(w, 409)
		return
	case err != nil:
		reject(w, 503)
		return
	}
	// A retry can add a link or recover a receipt without a catalog change.
	v.mu.Lock()
	if i, cached := v.cache.lookup[asset.ID]; cached && (v.cache.items[i].Upload.Owner == "" || form.LiveID != "") {
		v.loaded = time.Time{}
	}
	v.mu.Unlock()
	status := "created"
	code = 201
	if duplicate {
		status = "duplicate"
		code = 200
	}
	respond(w, code, map[string]string{"id": asset.ID, "status": status})
}
