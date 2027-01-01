package main

import (
	"bufio"
	"crypto/sha1" // Immich's mobile synchronization format
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	uploadImages = []string{".jpg", ".jpeg", ".heic", ".heif", ".png", ".webp", ".gif"}
	uploadVideos = []string{".mp4", ".mov", ".m4v"}
	livePhotoID  = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	reservedName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[1-9¹²³]|lpt[1-9¹²³]|conin\$|conout\$) *(\.|$)`)
)

type uploadForm struct {
	Created, Modified         time.Time
	Ext, SHA1, SHA256, LiveID string
	Hidden                    bool
	Size                      int64
}

// multipart.Part.FileName strips directory prefixes. Inspect the original
// disposition parameter, then discard everything except a supported extension.
func uploadNameOK(name string) bool {
	return name != "" && len(name) <= 1024 && utf8.ValidString(name) &&
		!strings.ContainsAny(name, "/\\:<>|\"?*") && !strings.HasPrefix(name, ".") &&
		!strings.HasSuffix(name, ".") && strings.TrimSpace(name) == name &&
		strings.IndexFunc(name, unicode.IsControl) < 0 && !reservedName.MatchString(name)
}

// Signature check only. Do not decode untrusted media in the gateway.
func uploadExtensions(header []byte) []string {
	switch http.DetectContentType(header) {
	case "image/jpeg":
		return []string{".jpg", ".jpeg"}
	case "image/png":
		return []string{".png"}
	case "image/webp":
		return []string{".webp"}
	case "image/gif":
		return []string{".gif"}
	}

	// Inspect the major brand. HEIF and MP4 may share compatible brands.
	if len(header) < 16 || string(header[4:8]) != "ftyp" {
		return nil
	}
	if size := binary.BigEndian.Uint32(header); size < 16 || size%4 != 0 || (len(header) < 512 && size > uint32(len(header))) {
		return nil
	}
	switch string(header[8:12]) {
	case "heic", "heix", "hevc", "hevx", "mif1", "msf1", "heim", "heis", "hevm", "hevs":
		return []string{".heic", ".heif"}
	case "qt  ", "isom", "iso2", "iso3", "iso4", "iso5", "iso6", "avc1", "mp41", "mp42", "M4V ", "M4VH", "M4VP":
		return uploadVideos
	}
	return nil
}

func uploadReadStatus(err error) int {
	var tooLarge *http.MaxBytesError
	var fileErr *os.PathError
	switch {
	case errors.As(err, &tooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.As(err, &fileErr), errors.Is(err, io.ErrShortWrite):
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}

// The caller owns the uncommitted file and caps the entire multipart envelope.
// Stream the file once, with a separate payload limit and bounded text fields.
func parseUpload(r *http.Request, dst *os.File, maxBytes int64) (uploadForm, int) {
	var zero, form uploadForm
	if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "multipart/form-data" {
		return zero, http.StatusUnsupportedMediaType
	}
	mr, err := r.MultipartReader()
	if err != nil {
		return zero, http.StatusBadRequest
	}
	fields := make(map[string]string)
	var extensions []string
	for {
		p, err := mr.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return zero, uploadReadStatus(err)
		}
		kind, params, err := mime.ParseMediaType(p.Header.Get("Content-Disposition"))
		name := params["name"]
		filename, isFile := params["filename"]
		_, seen := fields[name]
		if err != nil || kind != "form-data" || seen || len(p.Header.Values("Content-Disposition")) != 1 ||
			!slices.Contains([]string{"", "binary", "8bit"}, strings.ToLower(p.Header.Get("Content-Transfer-Encoding"))) {
			return zero, http.StatusBadRequest
		}
		switch name {
		case "assetData":
			if !uploadNameOK(filename) {
				return zero, http.StatusBadRequest
			}
			fields[name] = filename
			src := bufio.NewReader(p)
			first, err := src.Peek(512)
			if err != nil && err != io.EOF {
				return zero, uploadReadStatus(err)
			}
			if len(first) == 0 {
				return zero, http.StatusBadRequest
			}
			extensions = uploadExtensions(first)
			if extensions == nil {
				return zero, http.StatusUnsupportedMediaType
			}
			mobile, digest := sha1.New(), sha256.New()
			form.Size, err = io.Copy(io.MultiWriter(dst, mobile, digest), io.LimitReader(src, maxBytes))
			if err != nil {
				return zero, uploadReadStatus(err)
			}
			if _, err := src.ReadByte(); err == nil {
				return zero, http.StatusRequestEntityTooLarge
			} else if err != io.EOF {
				return zero, uploadReadStatus(err)
			}
			sum := mobile.Sum(nil)
			form.SHA1 = base64.StdEncoding.EncodeToString(sum)
			form.SHA256 = hex.EncodeToString(digest.Sum(nil))
			if checks := r.Header.Values("X-Immich-Checksum"); len(checks) > 1 ||
				len(checks) == 1 && checks[0] != form.SHA1 && !strings.EqualFold(checks[0], hex.EncodeToString(sum)) {
				return zero, http.StatusBadRequest
			}
		case "fileCreatedAt", "fileModifiedAt", "filename", "visibility", "livePhotoVideoId",
			"duration", "isFavorite", "metadata", "deviceId", "deviceAssetId":
			if isFile {
				return zero, http.StatusBadRequest
			}
			const limit = 16 << 10
			value, err := io.ReadAll(io.LimitReader(p, limit+1))
			if err != nil {
				return zero, uploadReadStatus(err)
			}
			if len(value) > limit {
				return zero, http.StatusRequestEntityTooLarge
			}
			fields[name] = string(value)
		default:
			return zero, http.StatusBadRequest
		}
	}
	filename := fields["assetData"]
	if filename == "" || form.Size == 0 {
		return zero, http.StatusBadRequest
	}
	// The iOS background uploader sends a temporary part name.
	if original, ok := fields["filename"]; ok {
		if !uploadNameOK(original) {
			return zero, http.StatusBadRequest
		}
		filename = original
	}
	form.Ext = strings.ToLower(path.Ext(filename))
	if !slices.Contains(extensions, form.Ext) {
		return zero, http.StatusUnsupportedMediaType
	}
	if form.Created, err = time.Parse(time.RFC3339Nano, fields["fileCreatedAt"]); err != nil {
		return zero, http.StatusBadRequest
	}
	if form.Modified, err = time.Parse(time.RFC3339Nano, fields["fileModifiedAt"]); err != nil {
		return zero, http.StatusBadRequest
	}
	form.Created, form.Modified = form.Created.UTC(), form.Modified.UTC()
	form.Hidden = fields["visibility"] == "hidden"
	form.LiveID = strings.ToLower(fields["livePhotoVideoId"])
	video := slices.Contains(uploadVideos, form.Ext)
	if !slices.Contains([]string{"", "timeline", "hidden"}, fields["visibility"]) ||
		(form.Hidden && !video) || (form.LiveID != "" && (video || !livePhotoID.MatchString(form.LiveID))) {
		return zero, http.StatusBadRequest
	}
	return form, 0
}
