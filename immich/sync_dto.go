package main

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
	var live any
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
		"deletedAt":     nil, "thumbhash": nil, "duration": nil, "libraryId": nil, "stackId": nil,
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
