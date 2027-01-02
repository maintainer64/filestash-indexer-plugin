package main

import (
	"math"
	"time"
)

func syncProfile(u User, kind string) map[string]any {
	user := map[string]any{
		"id": u.ID, "name": u.Name, "email": u.Email, "avatarColor": "primary",
		"profileChangedAt": mobileProfileDate, "hasProfileImage": false, "deletedAt": nil,
	}
	if kind != "UserV1" {
		user["isAdmin"] = false
		user["pinCode"] = nil
		user["oauthId"] = u.ID
		user["storageLabel"] = nil
		user["quotaSizeInBytes"] = nil
		user["quotaUsageInBytes"] = 0
	}
	return user
}

// The catalog contains filesystem timestamps, not camera metadata. Immich
// requires nullable fields to be present on stream entities. For day grouping
// it treats localDateTime as a wall clock, so use the library host timezone.
func (a Asset) checksumFor(u User) string {
	if a.Upload.Owner != "" && a.Upload.Owner == u.ID {
		return a.Upload.Checksum
	}
	return a.Checksum
}

func syncAsset(a Asset, u User) map[string]any {
	var live, duration any
	if a.Kind == "VIDEO" && a.durationMS > 0 {
		duration = a.durationMS
	}
	if a.Upload.LiveID != "" {
		live = a.Upload.LiveID
	}
	visibility := "timeline"
	if a.Upload.Hidden {
		visibility = "hidden"
	}
	return map[string]any{
		"id": a.ID, "ownerId": u.ID, "originalFileName": a.Name, "type": a.Kind,
		"checksum": a.checksumFor(u), "visibility": visibility, "isFavorite": false, "isEdited": false,
		"fileCreatedAt": a.Created.UTC(), "fileModifiedAt": a.Modified.UTC(), "createdAt": a.Created.UTC(),
		"localDateTime": a.Created.Local().Format("2006-01-02T15:04:05.000Z"),
		"deletedAt":     nil, "thumbhash": nil, "duration": duration, "libraryId": nil, "stackId": nil,
		"livePhotoVideoId": live, "width": nil, "height": nil,
	}
}

func syncExif(a Asset) map[string]any {
	return map[string]any{
		"assetId": a.ID, "fileSizeInByte": a.Size, "modifyDate": a.Modified.UTC(),
		"dateTimeOriginal": nil, "timeZone": nil, "description": nil, "rating": nil,
		"exifImageWidth": nil, "exifImageHeight": nil, "orientation": nil,
		"latitude": nil, "longitude": nil, "country": nil, "state": nil, "city": nil,
		"make": nil, "model": nil, "lensModel": nil, "fNumber": nil, "iso": nil,
		"focalLength": nil, "exposureTime": nil, "projectionType": nil, "profileDescription": nil, "fps": nil,
	}
}

func assetDTO(a Asset, u User) map[string]any {
	dto := syncAsset(a, u)
	delete(dto, "deletedAt")
	delete(dto, "stackId")
	dto["owner"] = map[string]any{
		"id": u.ID, "name": u.Name, "email": u.Email, "avatarColor": "primary",
		"profileChangedAt": mobileProfileDate, "profileImagePath": "",
	}
	dto["updatedAt"] = a.Modified.UTC()
	// Never expose the source directory, drive letter, or local cache path.
	dto["originalPath"] = a.Name
	dto["originalMimeType"] = mediaType(a)
	dto["isArchived"] = false
	dto["isOffline"] = false
	dto["isTrashed"] = false
	dto["hasMetadata"] = true
	dto["tags"] = []any{}
	dto["people"] = []any{}
	exif := syncExif(a)
	delete(exif, "assetId")
	delete(exif, "fps")
	delete(exif, "profileDescription")
	dto["exifInfo"] = exif
	return dto
}

// Immich stores integer face rectangles in the coordinate system given by
// imageWidth/Height. Map normalized boxes onto a fixed grid without opening
// originals. An older face can be linked even if it has no saved rectangle.
const syncFaceScale = 10000

func syncFaceBox(box []float64) [4]uint16 {
	if !validFaceBox(box) {
		return [4]uint16{}
	}
	scale := func(v float64) uint16 { return uint16(math.Round(min(1.0, max(0.0, v)) * syncFaceScale)) }
	x1, y1 := min(syncFaceScale-1, scale(box[0])), min(syncFaceScale-1, scale(box[1]))
	return [4]uint16{x1, y1, max(x1+1, scale(box[0]+box[2])), max(y1+1, scale(box[1]+box[3]))}
}

type syncAssetFaceDTO struct {
	ID          string     `json:"id"`
	AssetID     string     `json:"assetId"`
	PersonID    string     `json:"personId"`
	ImageWidth  int        `json:"imageWidth"`
	ImageHeight int        `json:"imageHeight"`
	X1          uint16     `json:"boundingBoxX1"`
	Y1          uint16     `json:"boundingBoxY1"`
	X2          uint16     `json:"boundingBoxX2"`
	Y2          uint16     `json:"boundingBoxY2"`
	SourceType  string     `json:"sourceType"`
	Visible     bool       `json:"isVisible"`
	DeletedAt   *time.Time `json:"deletedAt"`
}

func syncAssetFace(id, assetID, personID string, box [4]uint16) syncAssetFaceDTO {
	return syncAssetFaceDTO{
		ID: id, AssetID: assetID, PersonID: personID, ImageWidth: syncFaceScale, ImageHeight: syncFaceScale,
		X1: box[0], Y1: box[1], X2: box[2], Y2: box[3], SourceType: "machine-learning", Visible: true,
	}
}

func syncPerson(id, name, cover, owner string, updated int64) map[string]any {
	var face any
	if cover != "" {
		face = cover
	}
	return map[string]any{
		"id": id, "ownerId": owner, "name": name, "faceAssetId": face,
		"createdAt": mobileProfileDate, "updatedAt": time.UnixMilli(updated).UTC(),
		"birthDate": nil, "isHidden": false, "isFavorite": false, "color": nil,
	}
}
