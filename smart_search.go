package main

import (
	"database/sql/driver"
	"math/bits"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"modernc.org/sqlite"
)

// Local viewer metadata. Never expose vectors or thumbnail keys. MCP drops boxes.
type smartInfo struct {
	People   []smartPersonInfo `json:"people,omitempty"`
	City     string            `json:"city,omitempty"`
	Country  string            `json:"country,omitempty"`
	Camera   string            `json:"camera,omitempty"`
	Taken    string            `json:"taken,omitempty"`
	Lat      *float64          `json:"lat,omitempty"`
	Lon      *float64          `json:"lon,omitempty"`
	Altitude *float64          `json:"altitude,omitempty"`
	Similar  bool              `json:"similar,omitempty"`
}

type smartPersonInfo struct {
	ID   int64     `json:"id"`
	Name string    `json:"name,omitempty"`
	Box  []float64 `json:"box,omitempty"`
}

func (s smartInfo) empty() bool {
	return len(s.People) == 0 && s.City == "" && s.Country == "" &&
		s.Taken == "" && s.Camera == "" && s.Lat == nil && s.Lon == nil && s.Altitude == nil && !s.Similar
}

// A whole-library grant (scope "") is still an MCP grant. Keep these
// permissions separate from previews and originals, including on upgrades.
func smartForGrant(config smartConfig, grant mcpGrant) smartConfig {
	if !grant.Faces {
		config.Faces = false
	}
	if !grant.Locations {
		config.EXIF, config.Places = false, false
	}
	if !grant.Semantic {
		config.Similar, config.Description = false, false
	}
	return config
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction("smart_distance", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		a, ok := args[0].(int64)
		b, valid := args[1].(int64)
		if !ok || !valid {
			return nil, nil
		}
		return int64(bits.OnesCount64(uint64(a ^ b))), nil
	})
	// SQLite lower() and NOCASE only cover ASCII without ICU.
	sqlite.MustRegisterDeterministicScalarFunction("smart_fold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		s, _ := args[0].(string)
		return smartFold(s), nil
	})
}

func smartFold(s string) string {
	return strings.ReplaceAll(strings.ToLower(s), "ё", "е")
}

func cleanSmart(alias string) string {
	return alias + ".thumb<>'' AND " + smartNotDirty(alias)
}

func smartNotDirty(alias string) string {
	return "NOT EXISTS(SELECT 1 FROM dirty d WHERE d.path=" + alias + ".path)" +
		" AND NOT EXISTS(SELECT 1 FROM dirty d WHERE d.tree=1 AND instr(" + alias + ".path,d.path||'/')=1)"
}

func smartFilters(q url.Values, scope string, s smartConfig) (string, []any, error) {
	if q.Has("smart") {
		return "", nil, badQuery
	}
	for key, limit := range map[string]int{"place": 256, "person": 16, "person_name": 256, "similar": 4096} {
		if !q.Has(key) {
			continue
		}
		v := q.Get(key)
		if len(q[key]) != 1 || len(v) > limit || strings.TrimSpace(v) == "" || !utf8.ValidString(v) || strings.IndexByte(v, 0) >= 0 {
			return "", nil, badQuery
		}
	}
	var condition string
	var args []any
	if q.Has("people") || q.Has("person") || q.Has("person_name") {
		if !s.Faces || (q.Has("people") && (len(q["people"]) != 1 || q.Get("people") != "1")) {
			return "", nil, badQuery
		}
		condition += " AND EXISTS(SELECT 1 FROM smart_faces x JOIN smart_people p ON p.id=x.person WHERE x.thumb=files.thumb AND p.ignored=0"
		if person := q.Get("person"); person != "" {
			id, err := strconv.ParseInt(person, 10, 64)
			if err != nil || id <= 0 || id > 1<<53-1 || strconv.FormatInt(id, 10) != person {
				return "", nil, badQuery
			}
			condition += " AND p.id=?"
			args = append(args, id)
		}
		if name := q.Get("person_name"); name != "" {
			if utf8.RuneCountInString(name) > 64 {
				return "", nil, badQuery
			}
			condition += " AND instr(smart_fold(p.name),?)>0"
			args = append(args, smartFold(strings.TrimSpace(name)))
		}
		condition += ")"
	}
	if place := q.Get("place"); place != "" {
		if !s.EXIF || !s.Places {
			return "", nil, badQuery
		}
		place = smartFold(strings.TrimSpace(place))
		// Country codes are exact matches. City names include GeoNames aliases.
		country := map[string]string{"россия": "RU", "турция": "TR", "черногория": "ME", "russia": "RU", "turkey": "TR", "montenegro": "ME"}[place]
		if len(place) == 2 && place[0] >= 'a' && place[0] <= 'z' && place[1] >= 'a' && place[1] <= 'z' {
			country = strings.ToUpper(place)
		}
		if country != "" {
			condition += " AND EXISTS(SELECT 1 FROM smart_exif WHERE thumb=files.thumb AND country=?)"
			args = append(args, country)
		} else {
			condition += " AND EXISTS(SELECT 1 FROM smart_exif WHERE thumb=files.thumb AND instr(smart_fold(city||' '||city_aliases),?)>0)"
			args = append(args, place)
		}
	}
	if similar := q.Get("similar"); similar != "" {
		if !s.Similar || !validRelative(similar) {
			return "", nil, badQuery
		}
		// Bind the granted prefix on BOTH sides. A missing or dirty source
		// makes the scalar subquery NULL, never a match against hash zero.
		ref := scope + similar
		condition += " AND files.path<>? AND EXISTS(SELECT 1 FROM smart_hash h WHERE h.thumb=files.thumb AND smart_distance(h.hash," +
			"(SELECT r.hash FROM files src JOIN smart_hash r ON r.thumb=src.thumb WHERE src.path=? AND " + cleanSmart("src") + "))<=8)"
		args = append(args, ref, ref)
	}
	if condition != "" {
		// Keep the creation/path order indexes eligible. Using thumb<>'' here
		// makes SQLite scan the entire partial by_thumb index and sort every
		// matching photo before returning even the first 100 results.
		condition = " AND length(files.thumb)>0 AND " + smartNotDirty("files") + condition
	}
	return condition, args, nil
}

// Enrich only the returned page in the same SQLite snapshot. Build the
// projection from authorized columns, never read forbidden data for redaction.
func smartProjection(s smartConfig) string {
	var attrs []string
	if s.Faces {
		attrs = append(attrs, `'people',(SELECT json_group_array(json_object('id',id,'name',name,'box',json(box))) FROM (
            SELECT DISTINCT p.id,p.name,b.box FROM smart_faces x JOIN smart_people p ON p.id=x.person
            LEFT JOIN smart_boxes b ON b.thumb=x.thumb AND b.n=x.n
            WHERE x.thumb=f.thumb AND p.ignored=0 ORDER BY p.id))`)
	}
	if s.Similar {
		attrs = append(attrs, `'similar',json(CASE WHEN EXISTS(SELECT 1 FROM smart_hash WHERE thumb=f.thumb) THEN 'true' ELSE 'false' END)`)
	}
	if s.EXIF {
		fields := []string{"taken", "camera"}
		if s.Places {
			fields = append(fields, "city", "country", "lat", "lon", "altitude")
		}
		for _, field := range fields {
			attrs = append(attrs, "'"+field+"',e."+field)
		}
	}
	if len(attrs) == 0 {
		return ""
	}
	return "CASE WHEN " + cleanSmart("f") + " THEN json_object(" + strings.Join(attrs, ",") + ") ELSE '' END"
}
