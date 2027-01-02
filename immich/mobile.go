package main

import (
	"net/http"
)

// The iOS app probes these exact routes before it has a session. Keep this
// list separate from all handlers that can read the library or user data.
func publicMobile(w http.ResponseWriter, r *http.Request, origin string, configs ...photoIndex) bool {
	var idx photoIndex
	if len(configs) > 0 {
		idx = configs[0]
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	const button = "OpenID Connect"
	var body any
	switch r.URL.Path {
	case "/.well-known/immich", "/api/.well-known/immich":
		body = map[string]any{"api": map[string]string{"endpoint": origin + "/api"}}
	case "/api/server/ping":
		body = map[string]string{"res": "pong"}
	case "/api/server/version":
		// The client uses featureLevel for optional extensions to the API.
		body = map[string]any{"major": 4, "minor": 0, "patch": 1, "prerelease": nil, "featureLevel": 1}
	case "/api/server/features":
		body = map[string]bool{
			"oauth": true, "oauthAutoLaunch": false, "passwordLogin": false, "search": true,
			"smartSearch": idx.Description, "ocr": false, "map": false, "trash": false,
			"sidecar": false, "realtimeTranscoding": false, "duplicateDetection": false,
			"email": false, "configFile": false, "reverseGeocoding": false,
			"facialRecognition": idx.Faces, "importFaces": false,
		}
	case "/api/server/config":
		body = map[string]any{
			"externalDomain": origin, "isInitialized": true, "isOnboarded": true,
			"maintenanceMode": false, "publicUsers": false, "loginPageMessage": "",
			"oauthButtonText": button, "oauthAccountManagementUrl": "",
			"mapDarkStyleUrl": "", "mapLightStyleUrl": "", "minFaces": minimumFaces,
			"trashDays": 0, "userDeleteDelay": 0,
		}
	case "/api/server/media-types":
		// This endpoint tells the phone which local file types it may upload.
		body = map[string][]string{"image": {}, "video": {}, "sidecar": {}}
	case "/api/public/config":
		disabled := map[string]bool{"enabled": false}
		body = map[string]any{
			"ffmpeg":  map[string]any{"realtime": disabled},
			"map":     map[string]any{"enabled": false, "darkStyle": origin, "lightStyle": origin},
			"oauth":   map[string]any{"enabled": true, "autoLaunch": false, "buttonText": button},
			"passkey": disabled, "passwordLogin": disabled,
			"server": map[string]string{"loginPageMessage": ""},
		}
	default:
		return false
	}
	mobileResponse(w, r, body)
	return true
}

func mobileResponse(w http.ResponseWriter, r *http.Request, body any) {
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return
	}
	respond(w, http.StatusOK, body)
}

// A stable profile date avoids triggering a profile refresh on every login.
// This bridge has no writable user database.
const mobileProfileDate = "2027-01-01T00:00:00.000Z"

func userDTO(u User) map[string]any {
	return map[string]any{
		"id": u.ID, "name": u.Name, "email": u.Email,
		"profileImagePath": "", "avatarColor": "primary", "profileChangedAt": mobileProfileDate,
		"createdAt": mobileProfileDate, "updatedAt": mobileProfileDate, "deletedAt": nil,
		"isAdmin": false, "shouldChangePassword": false, "status": "active",
		"oauthId": u.ID, "clusterGroupId": u.ID, "license": nil, "storageLabel": nil,
		"quotaSizeInBytes": nil, "quotaUsageInBytes": 0,
	}
}

// UserApiRepository loads the entire preferences DTO alongside /users/me,
// even though only the memories flag is used when signing in.
func mobilePreferences(faces bool) map[string]any {
	hidden := map[string]bool{"enabled": false, "sidebarWeb": false}
	return map[string]any{
		"albums": map[string]string{"defaultAssetOrder": "desc"},
		"appriseNotifications": map[string]any{
			"enabled": false, "albumInvite": false, "albumUpdate": false, "tag": "",
			"urls": []string{}, "useServerConfig": false,
		},
		"cast":               map[string]bool{"gCastEnabled": false},
		"download":           map[string]any{"archiveSize": int64(4) << 30, "includeEmbeddedVideos": false},
		"emailNotifications": map[string]bool{"enabled": false, "albumInvite": false, "albumUpdate": false},
		"folders":            hidden, "sharedLinks": hidden, "tags": hidden,
		"memories":      map[string]any{"enabled": false, "duration": 5, "sidebarWeb": false},
		"people":        map[string]any{"enabled": faces, "sidebarWeb": false, "updateStrategy": "self", "minimumFaces": minimumFaces},
		"purchase":      map[string]any{"showSupportBadge": false, "hideBuyButtonUntil": "2022-02-12T00:00:00.000Z"},
		"ratings":       map[string]bool{"enabled": false},
		"recentlyAdded": map[string]bool{"sidebarWeb": false},
	}
}

// Called only after session validation. The iOS timeline itself is populated
// by /sync/stream. Login and preferences must not wait for the file index.
func privateMobile(w http.ResponseWriter, r *http.Request, assets []Asset, u User, configs ...photoIndex) bool {
	var idx photoIndex
	if len(configs) > 0 {
		idx = configs[0]
	}
	if r.Method == http.MethodPost {
		switch r.URL.Path {
		case "/api/auth/validateToken":
			respond(w, http.StatusOK, map[string]bool{"authStatus": true})
		case "/api/search/metadata", "/api/search/smart":
			mobileSearch(w, r, assets, u, idx)
		default:
			return false
		}
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	var body any
	switch r.URL.Path {
	case "/api/users/me", "/api/users/" + u.ID:
		body = userDTO(u)
	case "/api/users/me/preferences":
		body = mobilePreferences(idx.Faces)
	case "/api/users/me/onboarding":
		body = map[string]bool{"isOnboarded": true}
	case "/api/auth/status":
		body = map[string]bool{"password": false, "pinCode": false, "isElevated": false}
	case "/api/assets/statistics":
		q := r.URL.Query()
		images, videos := 0, 0
		visibility := q.Get("visibility")
		if q.Get("isFavorite") != "true" && q.Get("isTrashed") != "true" && (visibility == "" || visibility == "timeline") {
			for i := range assets {
				if assets[i].Upload.Hidden {
					continue
				}
				switch assets[i].Kind {
				case "IMAGE":
					images++
				case "VIDEO":
					videos++
				}
			}
		}
		body = map[string]int{"images": images, "videos": videos, "total": images + videos}
	case "/api/albums/statistics":
		body = map[string]int{"owned": 0, "shared": 0, "notShared": 0}
	case "/api/people":
		body = map[string]any{"people": []any{}, "total": 0, "hidden": 0, "hasNextPage": false}
	case "/api/memories/statistics":
		body = map[string]int{"total": 0}
	case "/api/albums", "/api/partners", "/api/tags", "/api/memories", "/api/stacks",
		"/api/notifications", "/api/shared-links", "/api/map/markers", "/api/passkeys",
		"/api/search/suggestions", "/api/search/cities", "/api/search/explore",
		"/api/search/person", "/api/search/places", "/api/view/folder/unique-paths", "/api/users":
		body = []any{}
	default:
		return false
	}
	mobileResponse(w, r, body)
	return true
}
