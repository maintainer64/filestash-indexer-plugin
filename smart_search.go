package main

import (
	"database/sql/driver"
	"math/bits"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"modernc.org/sqlite"
)

// Only human-readable metadata leaves the process. No embeddings, hashes,
// thumbnail IDs, face positions, other people's files or library-wide counts.
type smartInfo struct {
	People   []smartPersonInfo `json:"people,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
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
	ID   int64  `json:"id"`
	Name string `json:"name,omitempty"`
}

func (s smartInfo) empty() bool {
	return len(s.People) == 0 && len(s.Tags) == 0 && s.City == "" && s.Country == "" &&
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
		config.Objects, config.Semantic, config.Similar = false, false, false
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

// A small, explicit vocabulary. Preserve unknown words so a typo or a
// missing category never silently turns a narrow query into a broad one.
var tagAliases = map[string]string{
	"кот": "кошка", "коты": "кошка", "кошки": "кошка", "котенок": "кошка", "котик": "кошка", "cat": "кошка",
	"пес": "собака", "песик": "собака", "собаки": "собака", "щенок": "собака", "dog": "собака",
	"авто": "машина", "автомобиль": "машина", "автомобили": "машина", "машины": "машина", "car": "машина",
	"люди": "человек", "людей": "человек", "человека": "человек", "person": "человек", "people": "человек",
	"велосипеды": "велосипед", "велосипеде": "велосипед", "bicycle": "велосипед", "bike": "велосипед",
	"пляже": "пляж", "пляжи": "пляж", "beach": "пляж", "моря": "море", "морем": "море", "sea": "море",
	"закате": "закат", "закаты": "закат", "sunset": "закат", "лесу": "лес", "forest": "лес",
	"зимой": "зима", "winter": "зима", "снегу": "снег", "snow": "снег",
	"гора": "горы", "горах": "горы", "гор": "горы", "mountains": "горы",
	"компьютером": "компьютер", "компьютере": "компьютер", "computer": "компьютер", "пк": "компьютер",
	"ноутбуком": "ноутбук", "laptop": "ноутбук", "еды": "еда", "food": "еда",
	"башни": "башня", "башне": "башня", "tower": "башня", "самолете": "самолет", "plane": "самолет",
	"кирпичной": "кирпичная", "стены": "стена", "стеной": "стена", "стене": "стена",
	"цветок": "цветы", "осенью": "осень", "города": "город", "городе": "город", "самолета": "самолет",
	"скриншоты": "скриншот", "переписок": "переписка", "документы": "документ", "книги": "книга", "птицы": "птица",
	"семьи": "семья", "семейное": "семья", "праздники": "праздник", "свадьбы": "свадьба", "концерте": "концерт",
}

func smartTerms(text string) []string {
	words := strings.FieldsFunc(smartFold(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(words) > 8 {
		return nil
	}
	terms := make([]string, 0, len(words))
	for _, word := range words {
		switch word {
		case "в", "во", "на", "и", "у", "с", "со", "за", "из", "под", "над", "около", "the", "on", "in", "with", "and":
			continue
		}
		if alias, ok := tagAliases[word]; ok {
			word = alias
		}
		terms = append(terms, word)
	}
	return terms
}

// Derive the inverse vocabulary from the same labels the models emit.
// Tokenize both sides equally, including compounds such as "группа людей"
// and "хот-дог". This keeps the SQL predicate indexable.
var smartLabelsByWord = func() map[string][]string {
	byWord := map[string][]string{}
	add := func(label string) {
		for _, word := range smartTerms(label) {
			if !slices.Contains(byWord[word], label) {
				byWord[word] = append(byWord[word], label)
			}
		}
	}
	for _, label := range smartCOCO {
		add(label)
	}
	for _, prompt := range smartPrompts {
		add(prompt.label)
	}
	return byWord
}()

// Only static SQL fragments are returned by these helpers. All user terms
// and paths, including the similarity reference, are bound parameters.
func tagModules(s smartConfig) string {
	switch {
	case s.Semantic && s.Objects:
		return "module IN ('objects','semantic')"
	case s.Objects:
		return "module='objects'"
	case s.Semantic:
		return "module='semantic'"
	}
	return "0"
}

func cleanSmart(alias string) string {
	return alias + ".thumb<>'' AND " + smartNotDirty(alias)
}

func smartNotDirty(alias string) string {
	return "NOT EXISTS(SELECT 1 FROM dirty d WHERE d.path=" + alias + ".path)" +
		" AND NOT EXISTS(SELECT 1 FROM dirty d WHERE d.tree=1 AND instr(" + alias + ".path,d.path||'/')=1)"
}

func smartFilters(q url.Values, scope string, s smartConfig) (string, []any, error) {
	for key, limit := range map[string]int{"smart": 512, "place": 256, "person": 16, "person_name": 256, "similar": 4096} {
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
	if term := q.Get("smart"); term != "" {
		words := smartTerms(term)
		if !s.Objects && !s.Semantic || len(words) == 0 {
			return "", nil, badQuery
		}
		for _, word := range words {
			labels := smartLabelsByWord[word]
			if len(labels) == 0 {
				labels = []string{word}
			}
			placeholders := strings.Repeat("?,", len(labels)-1) + "?"
			condition += " AND EXISTS(SELECT 1 FROM smart_tags WHERE thumb=files.thumb AND " + tagModules(s) + " AND tag IN (" + placeholders + "))"
			for _, label := range labels {
				args = append(args, label)
			}
		}
	}
	if q.Has("person") || q.Has("person_name") {
		if !s.Faces {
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
		attrs = append(attrs, `'people',(SELECT json_group_array(json_object('id',id,'name',name)) FROM (
            SELECT DISTINCT p.id,p.name FROM smart_faces x JOIN smart_people p ON p.id=x.person
            WHERE x.thumb=f.thumb AND p.ignored=0 ORDER BY p.id))`)
	}
	if s.Objects || s.Semantic {
		attrs = append(attrs, `'tags',(SELECT json_group_array(tag) FROM (
            SELECT DISTINCT tag FROM smart_tags WHERE thumb=f.thumb AND `+tagModules(s)+` ORDER BY tag))`)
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
