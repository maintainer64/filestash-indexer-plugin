package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The mobile client uses the page-based MetadataSearchDto for non-AI
// searches. These are the fields it can send, plus lookups by ID or checksum.
type mobileSearchQuery struct {
	Page, Size                                     int
	ID, Checksum, Type, OriginalFileName           string
	Visibility, Order                              string
	TakenAfter, TakenBefore                        *time.Time
	CreatedAfter, CreatedBefore                    *time.Time
	UpdatedAfter, UpdatedBefore                    *time.Time
	IsFavorite, IsOffline                          bool
	IsNotInAlbum, IsMotion                         *bool
	PersonIDs, TagIDs, AlbumIDs                    []string
	Country, State, City, Make, Model              string
	Description, OCR                               string
	Rating                                         *int
	WithDeleted, WithExif, WithPeople, WithStacked bool
}

func (q mobileSearchQuery) matches(a *Asset) bool {
	// Missing catalog metadata cannot satisfy positive filters.
	if (q.Visibility != "" && q.Visibility != "timeline") || a.Upload.Hidden || q.IsFavorite || q.IsOffline ||
		(q.IsMotion != nil && *q.IsMotion != (a.Upload.LiveID != "")) ||
		(q.IsNotInAlbum != nil && !*q.IsNotInAlbum) || len(q.PersonIDs)+len(q.TagIDs)+len(q.AlbumIDs) != 0 ||
		q.Country != "" || q.State != "" || q.City != "" || q.Make != "" || q.Model != "" ||
		q.Description != "" || q.OCR != "" || q.Rating != nil {
		return false
	}
	if (q.ID != "" && q.ID != a.ID) || (q.Checksum != "" && q.Checksum != a.Checksum) ||
		(q.Type != "" && q.Type != a.Kind) {
		return false
	}
	if (q.TakenAfter != nil && a.Created.Before(*q.TakenAfter)) ||
		(q.TakenBefore != nil && a.Created.After(*q.TakenBefore)) ||
		(q.CreatedAfter != nil && a.Created.Before(*q.CreatedAfter)) ||
		(q.CreatedBefore != nil && a.Created.After(*q.CreatedBefore)) ||
		(q.UpdatedAfter != nil && a.Modified.Before(*q.UpdatedAfter)) ||
		(q.UpdatedBefore != nil && a.Modified.After(*q.UpdatedBefore)) {
		return false
	}
	return q.OriginalFileName == "" || strings.Contains(strings.ToLower(a.Name), q.OriginalFileName)
}

func mobileSearch(w http.ResponseWriter, r *http.Request, assets []Asset, u User) {
	q := &mobileSearchQuery{Page: 1, Size: 250, Order: "desc"}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&q) != nil || q == nil || dec.Decode(new(any)) != io.EOF ||
		q.Page < 1 || q.Size < 1 || q.Size > 1000 || (q.Order != "asc" && q.Order != "desc") {
		respond(w, http.StatusBadRequest, map[string]string{"message": "Invalid metadata query"})
		return
	}

	// List is already ordered by created DESC, path DESC. Avoid sorting the
	// shared slice, and materialize only the requested page.
	q.OriginalFileName = strings.ToLower(q.OriginalFileName)
	items := make([]map[string]any, 0, min(q.Size, len(assets)))
	var nextPage *string
	if q.Page-1 <= len(assets)/q.Size {
		skip := (q.Page - 1) * q.Size
		for i := range assets {
			if q.Order == "asc" {
				i = len(assets) - 1 - i
			}
			asset := assets[i]
			asset.Checksum = asset.checksumFor(u)
			if !q.matches(&asset) {
				continue
			}
			if skip > 0 {
				skip--
				continue
			}
			if len(items) == q.Size {
				page := strconv.Itoa(q.Page + 1)
				nextPage = &page
				break
			}
			items = append(items, assetDTO(assets[i], u))
		}
	}
	respond(w, http.StatusOK, map[string]any{"assets": map[string]any{
		"count": len(items), "items": items, "nextPage": nextPage, "nextCursor": nil,
	}})
}
