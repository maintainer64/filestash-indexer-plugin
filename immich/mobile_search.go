package main

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Immich 4.0.1 mobile sends the flat, page-based DTOs. A people-only
// search goes to metadata, text and reference-image searches go to smart.
// Keep rejecting unknown filters instead of silently returning the timeline.
type mobileSearchQuery struct {
	Page, Size                                     int
	Query, QueryAssetID, Language                  string
	ID, Checksum, Type, OriginalFileName           string
	Visibility, Order                              string
	TakenAfter, TakenBefore                        *time.Time
	CreatedAfter, CreatedBefore                    *time.Time
	UpdatedAfter, UpdatedBefore                    *time.Time
	IsFavorite, IsOffline, IsEncoded               bool
	LibraryID, LensModel                           string
	TrashedAfter, TrashedBefore                    *time.Time
	IsNotInAlbum, IsMotion                         *bool
	PersonIDs, TagIDs, AlbumIDs                    []string
	Country, State, City, Make, Model              string
	Description, OCR                               string
	Rating                                         *int
	WithDeleted, WithExif, WithPeople, WithStacked bool
}

func (q *mobileSearchQuery) supported(idx photoIndex) bool {
	for _, id := range q.PersonIDs {
		if !livePhotoID.MatchString(id) {
			return false
		}
	}
	return (q.Type == "" || q.Type == "IMAGE" || q.Type == "VIDEO") && (q.Visibility == "" || q.Visibility == "timeline") &&
		!q.IsFavorite && !q.IsOffline && !q.IsEncoded && q.TrashedAfter == nil && q.TrashedBefore == nil &&
		(q.IsNotInAlbum == nil || *q.IsNotInAlbum) && len(q.TagIDs)+len(q.AlbumIDs) == 0 &&
		q.Country == "" && q.State == "" && q.City == "" && q.Make == "" && q.Model == "" &&
		q.LensModel == "" && q.LibraryID == "" && q.Description == "" && q.OCR == "" && q.Rating == nil &&
		(len(q.PersonIDs) == 0 || idx.Faces) &&
		(q.QueryAssetID == "" || (idx.Description && idx.RankAsset != nil))
}

func (q *mobileSearchQuery) matches(a *Asset, u User, idx photoIndex) bool {
	if a.Upload.Hidden || (q.IsMotion != nil && *q.IsMotion != (a.Upload.LiveID != "")) {
		return false
	}
	if (q.ID != "" && q.ID != a.ID) || (q.Checksum != "" && q.Checksum != a.checksumFor(u)) ||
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
	if q.OriginalFileName != "" && !strings.Contains(strings.ToLower(a.Name), q.OriginalFileName) {
		return false
	}
	if len(q.PersonIDs) != 0 {
		faces := idx.People[a.ID]
		if len(faces) < len(q.PersonIDs) {
			return false
		}
		for _, id := range q.PersonIDs {
			if !slices.ContainsFunc(faces, func(f photoFace) bool { return f.ID == id }) {
				return false
			}
		}
	}
	return true
}

// When description search is disabled, search only visible filenames and,
// if allowed, the names of visible people. Never match the local path.
func mobileTextMatch(a *Asset, idx photoIndex, text string) bool {
	if strings.Contains(strings.ToLower(a.Name), text) {
		return true
	}
	return idx.Faces && slices.ContainsFunc(idx.People[a.ID], func(f photoFace) bool {
		return strings.Contains(strings.ToLower(f.Name), text) && livePhotoID.MatchString(f.ID)
	})
}

// Return positions in the authorized snapshot. A ranked response may be
// empty or include stale IDs. Never reorder the shared slice or use the
// index as an independent source of assets.
func (q *mobileSearchQuery) ranked(r *http.Request, assets []Asset, idx photoIndex) ([]int, error) {
	rank, term := idx.Rank, q.Query
	if q.QueryAssetID != "" {
		if !slices.ContainsFunc(assets, func(a Asset) bool { return a.ID == q.QueryAssetID && !a.Upload.Hidden }) {
			return nil, nil
		}
		rank, term = idx.RankAsset, q.QueryAssetID
	}
	scores, err := rank(r.Context(), term)
	if err != nil {
		return nil, err
	}
	order := make([]int, 0, min(len(assets), len(scores)))
	for i := range assets {
		if _, ok := scores[assets[i].ID]; ok {
			order = append(order, i)
		}
	}
	slices.SortStableFunc(order, func(i, j int) int {
		return cmp.Compare(scores[assets[i].ID], scores[assets[j].ID])
	})
	return order, nil
}

func mobileSearch(w http.ResponseWriter, r *http.Request, assets []Asset, u User, idx photoIndex) {
	smart := r.URL.Path == "/api/search/smart"
	q := &mobileSearchQuery{Page: 1, Size: 250, Order: "desc"}
	if smart {
		q.Size = 100
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&q) != nil || q == nil || dec.Decode(new(any)) != io.EOF ||
		q.Page < 1 || q.Size < 1 || q.Size > 1000 || (q.Order != "asc" && q.Order != "desc") ||
		len(q.Query) > 1024 || strings.ContainsRune(q.Query, 0) || (q.Query != "" && q.QueryAssetID != "") ||
		(!smart && (q.Query != "" || q.QueryAssetID != "" || q.Language != "")) {
		respond(w, http.StatusBadRequest, map[string]string{"message": "Invalid search query"})
		return
	}
	q.Query = strings.TrimSpace(q.Query)
	if smart && q.Query == "" && q.QueryAssetID == "" && len(q.PersonIDs) == 0 {
		respond(w, http.StatusBadRequest, map[string]string{"message": "Missing search query"})
		return
	}
	slices.Sort(q.PersonIDs)
	q.PersonIDs = slices.Compact(q.PersonIDs)
	q.OriginalFileName = strings.ToLower(q.OriginalFileName)
	items := make([]map[string]any, 0, min(q.Size, len(assets)))
	var nextPage *string
	if q.supported(idx) && q.Page-1 <= len(assets)/q.Size {
		skip := (q.Page - 1) * q.Size
		count := len(assets)
		ranked := q.QueryAssetID != "" || (q.Query != "" && idx.Description && idx.Rank != nil)
		var order []int
		var fallback string
		if ranked {
			var err error
			order, err = q.ranked(r, assets, idx)
			if err != nil {
				reject(w, http.StatusServiceUnavailable)
				return
			}
			count = len(order)
		} else {
			fallback = strings.ToLower(q.Query)
		}
		for i := range count {
			if ranked {
				i = order[i]
			} else if q.Order == "asc" {
				i = count - 1 - i
			}
			a := &assets[i]
			if !q.matches(a, u, idx) || (fallback != "" && !mobileTextMatch(a, idx, fallback)) {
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
			dto := assetDTO(*a, u)
			if q.WithPeople && idx.Faces {
				dto["people"] = assetPeopleDTO(*a, idx)
			}
			items = append(items, dto)
		}
	}
	respond(w, http.StatusOK, map[string]any{"assets": map[string]any{
		"count": len(items), "items": items, "nextPage": nextPage, "nextCursor": nil,
	}})
}
