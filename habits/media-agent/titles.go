package main

// Названия плиток на разных языках и годы сезонов.
//
// Плитки подписаны именами папок вперемешку: «Dexter (2006)», «TheLasOfUs»,
// «Отчаянные домохозяйки - Desperate Housewives». Здесь у каждого фильма и
// сериала — оригинальное название и названия на языках из админки, и на
// главной показывается выбранный язык и всегда год: «Декстер (2006)».
//
// Названия берутся из Wikidata (подписи записи на языках), а не переводятся:
// прокатное название часто совсем другое («The Edge of Seventeen» — «Почти
// 17»). Запись — Q-id из описания (info.go). Годы сезонов — из TVmaze.
//
// Папки на диске не переименовываются: всё лежит в titles.json, ключ — путь
// (едет за папкой в moveMemory, попадает в копию разметки). Правленное руками
// повторный поиск не трогает.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type titleRec struct {
	QID    string            `json:"qid,omitempty"`    // по какой записи искали
	Orig   string            `json:"orig,omitempty"`   // название в оригинале
	Names  map[string]string `json:"names,omitempty"`  // язык → название
	Tried  []string          `json:"tried,omitempty"`  // какие языки уже искали
	Year   int               `json:"year,omitempty"`   // только у сезонов
	Edited []string          `json:"edited,omitempty"` // "orig", "name:ru", "year"
	At     int64             `json:"at,omitempty"`     // когда искали
}

func (r titleRec) edited(f string) bool { return slices.Contains(r.Edited, f) }

type titlesStore struct {
	mu    sync.Mutex
	path  string
	Langs []string            `json:"langs"`
	Items map[string]titleRec `json:"items"`
}

var defaultLangs = []string{"ru"}

func newTitlesStore(cacheDir string) *titlesStore {
	ts := &titlesStore{path: filepath.Join(cacheDir, "titles.json")}
	if data, err := os.ReadFile(ts.path); err == nil {
		_ = json.Unmarshal(data, ts)
	}
	if ts.Items == nil {
		ts.Items = map[string]titleRec{}
	}
	if len(ts.Langs) == 0 {
		ts.Langs = append([]string{}, defaultLangs...)
	}
	return ts
}

func (ts *titlesStore) saveLocked() {
	if data, err := json.MarshalIndent(ts, "", " "); err == nil {
		_ = writeAtomic(ts.path, data)
	}
}

func (ts *titlesStore) get(p string) titleRec {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	r := ts.Items[p]
	// копия: update правит карту и списки на месте, а читают их без замка
	r.Names, r.Tried, r.Edited = maps.Clone(r.Names), slices.Clone(r.Tried), slices.Clone(r.Edited)
	return r
}

func (ts *titlesStore) update(p string, fn func(r *titleRec)) titleRec {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	r := ts.Items[p]
	r.Names, r.Tried, r.Edited = maps.Clone(r.Names), slices.Clone(r.Tried), slices.Clone(r.Edited)
	if r.Names == nil {
		r.Names = map[string]string{}
	}
	fn(&r)
	if len(r.Names) == 0 {
		r.Names = nil
	}
	ts.Items[p] = r
	ts.saveLocked()
	return r
}

func (ts *titlesStore) langs() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]string{}, ts.Langs...)
}

func (ts *titlesStore) setLangs(langs []string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.Langs = append([]string{}, langs...)
	ts.saveLocked()
}

func (ts *titlesStore) move(old, neu string, isDir bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	changed := false
	for p, r := range ts.Items {
		if to, ok := movedCollPath(p, old, neu, isDir); ok {
			delete(ts.Items, p)
			ts.Items[to] = r
			changed = true
		}
	}
	if changed {
		ts.saveLocked()
	}
}

var reLang = regexp.MustCompile(`^[a-z]{2,3}$`)

// --- разбор имён ---

var reYearSuffix = regexp.MustCompile(`\s*[(\[]\s*(?:19|20)\d{2}(?:\s*[-–—]\s*(?:(?:19|20)\d{2})?)?\s*[)\]]\s*$`)

// stripYearSuffix убирает год в скобках в конце имени: год допишется свой.
func stripYearSuffix(name string) string {
	return strings.TrimSpace(reYearSuffix.ReplaceAllString(name, ""))
}

var (
	reSeasonWord = regexp.MustCompile(`(?i)(?:season|сезон)[\s._-]*0*(\d{1,2})(?:\D|$)`)
	reSeasonS    = regexp.MustCompile(`(?i)(?:^|[\s._-])s0*(\d{1,2})(?:$|[\s._-]|e\d)`)
	reSeasonBare = regexp.MustCompile(`^\s*0*(\d{1,2})\s*$`)
)

// seasonNumber — номер сезона по имени папки; 0 — не сезон. «Серии» —
// мини-сериал без сезонов, то есть первый.
func seasonNumber(name string) int {
	if name == "Серии" {
		return 1
	}
	if isExtrasDir(name) {
		return 0
	}
	for _, re := range []*regexp.Regexp{reSeasonWord, reSeasonS, reSeasonBare} {
		if m := re.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return 0
}

// --- сеть ---

// titleFetchFn — оригинал и названия записи Wikidata; в тестах подменяется.
var titleFetchFn = fetchTitles

// seasonYearsFn — год каждого сезона (номер → год); в тестах подменяется.
var seasonYearsFn = fetchSeasonYears

var reWikiSuffix = regexp.MustCompile(`\s*\(([^()]*)\)$`)

// reWikiKind — уточнение статьи: «(фильм, 2007)», «(сериал)», «(TV series)».
var reWikiKind = regexp.MustCompile(`(?i)фильм|сериал|аниме|мульт|минисериал|film|movie|series|anime|^(?:19|20)\d{2}$`)

// cleanWikiTitle убирает уточнение в скобках в конце: подписи Wikidata
// иногда повторяют заголовок статьи — «Искупление (фильм, 2007)». Скобки со
// смыслом («(Volume 1)») остаются.
func cleanWikiTitle(t string) string {
	t = strings.TrimSpace(t)
	if m := reWikiSuffix.FindStringSubmatch(t); m != nil && reWikiKind.MatchString(strings.TrimSpace(m[1])) {
		return strings.TrimSpace(t[:len(t)-len(m[0])])
	}
	return t
}

func fetchTitles(qid string, langs []string) (string, map[string]string, error) {
	want := append(append([]string{}, langs...), "en")
	var res struct {
		Entities map[string]struct {
			Labels map[string]struct {
				Value string `json:"value"`
			} `json:"labels"`
			Claims    map[string][]wdClaim `json:"claims"`
			Sitelinks map[string]struct {
				Title string `json:"title"`
			} `json:"sitelinks"`
		} `json:"entities"`
	}
	sites := make([]string, len(want))
	for i, l := range want {
		sites[i] = l + "wiki"
	}
	u := wikidataAPI + "action=wbgetentities&props=labels|claims|sitelinks&languages=" +
		url.QueryEscape(strings.Join(want, "|")) + "&sitefilter=" + url.QueryEscape(strings.Join(sites, "|")) +
		"&ids=" + url.QueryEscape(qid)
	if err := getJSON(u, &res); err != nil {
		return "", nil, err
	}
	e, ok := res.Entities[qid]
	if !ok {
		return "", nil, errors.New("Wikidata: записи нет")
	}
	names := map[string]string{}
	for _, l := range want {
		if v := cleanWikiTitle(e.Labels[l].Value); v != "" {
			names[l] = v
		} else if t := e.Sitelinks[l+"wiki"].Title; t != "" {
			// «Начало (фильм, 2010)» → «Начало»
			names[l] = cleanWikiTitle(t)
		}
	}
	orig := ""
	for _, c := range e.Claims["P1476"] { // «название» на языке оригинала
		var v struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(c.MainSnak.DataValue.Value, &v) == nil && v.Text != "" && c.Rank != "deprecated" {
			orig = v.Text
			break
		}
	}
	if orig == "" {
		orig = names["en"]
	}
	if !slices.Contains(langs, "en") {
		delete(names, "en")
	}
	return orig, names, nil
}

func fetchSeasonYears(imdb, title string) (map[int]int, error) {
	var show struct {
		ID int `json:"id"`
	}
	if imdb != "" {
		_ = getJSON("https://api.tvmaze.com/lookup/shows?imdb="+url.QueryEscape(imdb), &show)
	}
	if show.ID == 0 && title != "" {
		_ = getJSON("https://api.tvmaze.com/singlesearch/shows?q="+url.QueryEscape(title), &show)
	}
	if show.ID == 0 {
		return nil, errors.New("TVmaze: сериал не нашёлся")
	}
	var seasons []struct {
		Number       int    `json:"number"`
		PremiereDate string `json:"premiereDate"`
	}
	if err := getJSON(fmt.Sprintf("https://api.tvmaze.com/shows/%d/seasons", show.ID), &seasons); err != nil {
		return nil, err
	}
	out := map[int]int{}
	for _, se := range seasons {
		if len(se.PremiereDate) >= 4 {
			if y, err := strconv.Atoi(se.PremiereDate[:4]); err == nil && se.Number > 0 {
				out[se.Number] = y
			}
		}
	}
	return out, nil
}

// --- поиск ---

var titleLocks sync.Map

// titleNeeded — названия ещё не искали, сменилась запись Wikidata или в
// админке добавили язык.
func (s *server) titleNeeded(p string) bool {
	r := s.titles.get(p)
	if r.At == 0 {
		return true
	}
	if inf, ok := readInfo(p); ok && inf.QID != "" && inf.QID != r.QID {
		return true
	}
	for _, l := range s.titles.langs() {
		if !slices.Contains(r.Tried, l) {
			return true
		}
	}
	return false
}

// titleTiles — все фильмы и сериалы видеобиблиотек: путь и раздел.
func (s *server) titleTiles() (paths []string, section map[string]string, tiles map[string]catTile) {
	films, series, anime := s.rawVideoTiles()
	section, tiles = map[string]string{}, map[string]catTile{}
	for sec, list := range map[string][]catTile{"films": films, "series": series, "anime": anime} {
		for _, t := range list {
			if p, ok := agentStore.pathOf(t.ID); ok {
				paths = append(paths, p)
				section[p], tiles[p] = sec, t
			}
		}
	}
	sort.Strings(paths)
	return
}

func (s *server) titleTargets() []string {
	paths, _, _ := s.titleTiles()
	var out []string
	for _, p := range paths {
		if s.titleNeeded(p) {
			out = append(out, p)
		}
	}
	return out
}

// ensureTitles ищет названия плитки (и годы её сезонов). force — искать,
// даже если уже искали.
func (s *server) ensureTitles(p string, force bool) error {
	lock, _ := titleLocks.LoadOrStore(p, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if !force && !s.titleNeeded(p) {
		return nil
	}
	inf, ok := readInfo(p)
	if !ok {
		var err error
		if inf, err = s.ensureInfo(p, s.remember(p)); err != nil {
			return fmt.Errorf("нет описания: %v", err)
		}
	}
	langs := s.titles.langs()
	infoSem <- struct{}{}
	qid := inf.QID
	if qid == "" {
		if qid = qidOf(inf); qid != "" {
			inf.QID = qid
			_ = writeInfo(p, inf)
		}
	}
	var (
		orig  string
		names map[string]string
		err   error
	)
	if qid != "" {
		orig, names, err = titleFetchFn(qid, langs)
	}
	<-infoSem
	if err != nil {
		return err // сбой сети: попробуем в другой раз
	}
	s.titles.update(p, func(r *titleRec) {
		if qid != r.QID { // другая запись — найденное прежней не годится
			for l := range r.Names {
				if !r.edited("name:" + l) {
					delete(r.Names, l)
				}
			}
		}
		if orig != "" && !r.edited("orig") {
			r.Orig = orig
		}
		for _, l := range langs {
			if v := names[l]; v != "" && !r.edited("name:"+l) {
				r.Names[l] = v
			}
		}
		r.QID, r.Tried, r.At = qid, langs, time.Now().Unix()
	})
	if qid == "" {
		return errors.New("нет записи в Wikidata — поправьте описание (ℹ) и найдите заново")
	}
	return s.ensureSeasonYears(p, inf, orig)
}

// seasonDirs — папки сезонов сериала с номерами (без доп материалов).
func seasonDirs(p string) map[string]int {
	out := map[string]int{}
	for _, part := range seriesParts(p) {
		if part.extra || part.path == p {
			continue
		}
		if n := seasonNumber(filepath.Base(part.path)); n > 0 {
			out[part.path] = n
		}
	}
	return out
}

func (s *server) ensureSeasonYears(p string, inf *itemInfo, orig string) error {
	dirs := seasonDirs(p)
	if len(dirs) == 0 {
		return nil
	}
	title := orig
	if title == "" {
		title = inf.Title
	}
	infoSem <- struct{}{}
	years, err := seasonYearsFn(inf.IMDb, title)
	<-infoSem
	if err != nil {
		return err
	}
	for d, n := range dirs {
		if y := years[n]; y > 0 {
			s.titles.update(d, func(r *titleRec) {
				if !r.edited("year") {
					r.Year = y
				}
			})
		}
	}
	return nil
}

func (s *server) quietTitles(t *task, item string) error {
	return s.ensureTitles(item, false)
}

// --- каталог ---

// applyLang подписывает фильмы и сериалы на языке lang с годом и
// проставляет годы сезонов. Пустой lang — имена не трогаются (так их видят
// старые страницы и админка).
func (s *server) applyLang(lang string, lists ...[]catTile) {
	var walk func(list []catTile)
	walk = func(list []catTile) {
		changed := false
		for i := range list {
			t := &list[i]
			if t.Kind == "collection" {
				walk(t.Items)
				continue
			}
			if t.Kind != "film" && t.Kind != "series" {
				continue
			}
			p, ok := agentStore.pathOf(t.ID)
			if !ok {
				continue
			}
			if lang != "" {
				name := s.titles.get(p).Names[lang]
				if name == "" {
					name = t.Name
				}
				name = stripYearSuffix(name)
				if t.Year > 0 {
					name += " (" + strconv.Itoa(t.Year) + ")"
				}
				if name != t.Name {
					t.Name, changed = name, true
				}
			}
			for j := range t.Seasons {
				se := &t.Seasons[j]
				if se.Extra {
					continue
				}
				if se.ID == t.ID {
					if len(t.Seasons) == 1 { // мини-сериал: сезон — сам сериал
						se.Year = t.Year
					}
					continue
				}
				if sp, ok := agentStore.pathOf(se.ID); ok {
					se.Year = s.titles.get(sp).Year
				}
			}
		}
		if changed {
			sort.SliceStable(list, func(a, b int) bool {
				if list[a].Fav != list[b].Fav {
					return list[a].Fav
				}
				return naturalLess(list[a].Name, list[b].Name)
			})
		}
	}
	for _, l := range lists {
		walk(l)
	}
}

// GET /api/langs — языки для кнопки на главной.
func (s *server) langsAPI(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"langs": s.titles.langs()})
}

// --- админка ---

func tileYear(p string) (int, bool) {
	if inf, ok := readInfo(p); ok && inf.Year > 0 {
		edited := slices.Contains(inf.EditedFields, "year") || (inf.Edited && len(inf.EditedFields) == 0)
		return inf.Year, edited
	}
	return pickYear(filepath.Base(p)), false
}

// GET /api/admin/titles?lang=
func (s *server) adminTitles(w http.ResponseWriter, r *http.Request) {
	langs := s.titles.langs()
	lang := r.URL.Query().Get("lang")
	if !slices.Contains(langs, lang) {
		lang = langs[0]
	}
	paths, section, tiles := s.titleTiles()
	rows := make([]map[string]any, 0, len(paths))
	for _, p := range paths {
		t := tiles[p]
		rec := s.titles.get(p)
		year, yearEdited := tileYear(p)
		name := t.Name
		if m := s.meta.title(p); m != "" {
			name = m
		}
		edited := append([]string{}, rec.Edited...)
		if yearEdited {
			edited = append(edited, "year")
		}
		row := map[string]any{"id": t.ID, "section": section[p], "name": name, "orig": rec.Orig,
			"title": rec.Names[lang], "names": rec.Names, "year": year, "qid": rec.QID, "edited": edited, "at": rec.At}
		if n := len(seasonDirs(p)); n > 0 {
			row["seasons"] = n
		}
		rows = append(rows, row)
	}
	order := map[string]int{"films": 0, "series": 1, "anime": 2}
	sort.SliceStable(rows, func(a, b int) bool {
		if sa, sb := order[rows[a]["section"].(string)], order[rows[b]["section"].(string)]; sa != sb {
			return sa < sb
		}
		return naturalLess(rows[a]["name"].(string), rows[b]["name"].(string))
	})
	writeJSON(w, http.StatusOK, map[string]any{"langs": langs, "lang": lang, "rows": rows,
		"missing": len(s.titleTargets())})
}

func addEdited(r *titleRec, f string, on bool) {
	r.Edited = slices.DeleteFunc(r.Edited, func(x string) bool { return x == f })
	if on {
		r.Edited = append(r.Edited, f)
	}
	if len(r.Edited) == 0 {
		r.Edited = nil
	}
}

// PUT /api/admin/titles {id, field: name|orig|year, lang?, value} — правка
// руками. Пустое значение — вернуть найденное автоматически.
func (s *server) adminTitleEdit(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string `json:"id"`
		Field string `json:"field"`
		Lang  string `json:"lang"`
		Value string `json:"value"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	p, ok := agentStore.pathOf(req.ID)
	if !ok || !s.inRoots(p) || !exists(p) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "не найдено"})
		return
	}
	bad := func(msg string) { writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg}) }
	switch req.Field {
	case "name", "orig":
		v, err := cleanDisplayTitle(req.Value)
		if err != nil {
			bad(err.Error())
			return
		}
		if req.Field == "name" && !reLang.MatchString(req.Lang) {
			bad("неверный язык")
			return
		}
		s.titles.update(p, func(rec *titleRec) {
			if req.Field == "orig" {
				rec.Orig = v
				addEdited(rec, "orig", v != "")
				return
			}
			if v == "" {
				delete(rec.Names, req.Lang)
			} else {
				rec.Names[req.Lang] = v
			}
			addEdited(rec, "name:"+req.Lang, v != "")
			if v == "" { // пусть ночной поиск вернёт найденное
				rec.Tried = slices.DeleteFunc(rec.Tried, func(x string) bool { return x == req.Lang })
			}
		})
		if v != "" {
			s.findByManualTitle(p)
		}
	case "year":
		y := 0
		if v := strings.TrimSpace(req.Value); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1880 || n > time.Now().Year()+5 {
				bad("год — четыре цифры")
				return
			}
			y = n
		}
		if s.isRoot(filepath.Dir(p)) { // фильм или сериал — год в описании
			old, _ := readInfo(p)
			neu := &itemInfo{}
			if old != nil {
				*neu = *old
			}
			neu.Year = y
			markEdited(old, neu)
			if err := writeInfo(p, neu); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
				return
			}
		} else { // сезон
			s.titles.update(p, func(rec *titleRec) {
				rec.Year = y
				addEdited(rec, "year", y != 0)
			})
		}
	default:
		bad("неизвестное поле")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// POST /api/admin/titles/fetch {id} — найти заново одну плитку (правленное
// руками остаётся).
func (s *server) adminTitleFetch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	p, ok := agentStore.pathOf(req.ID)
	if !ok || !s.inRoots(p) || !exists(p) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "не найдено"})
		return
	}
	if err := s.ensureTitles(p, true); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// POST /api/admin/titles/run — найти недостающее у всех.
func (s *server) adminTitlesRun(w http.ResponseWriter, r *http.Request) {
	items := s.titleTargets()
	if len(items) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "делать нечего: у всех названия уже искали"})
		return
	}
	for _, j := range s.quiet.list() {
		if j.Kind == "titles" {
			s.quiet.drop(j.ID)
		}
	}
	job := s.quiet.add(quietJob{Kind: "titles", Now: true, Items: items,
		Title: fmt.Sprintf("Переводы названий: %d плиток", len(items))})
	s.startTask(w, "quiet-titles", "🌐 "+job.Title, func(ctx context.Context, t *task) error {
		return s.runQuietJob(ctx, t, job.ID)
	})
}

// PUT /api/admin/titles/langs {langs}
func (s *server) adminTitleLangs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Langs []string `json:"langs"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	var langs []string
	for _, l := range req.Langs {
		l = strings.ToLower(strings.TrimSpace(l))
		if !reLang.MatchString(l) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "код языка — 2–3 латинские буквы: ru, en, de"})
			return
		}
		if !slices.Contains(langs, l) {
			langs = append(langs, l)
		}
	}
	if len(langs) == 0 || len(langs) > 12 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "нужен хотя бы один язык"})
		return
	}
	s.titles.setLangs(langs)
	writeJSON(w, http.StatusOK, map[string]any{"langs": langs})
}

// GET /api/admin/titles/seasons?id= — годы сезонов сериала.
func (s *server) adminTitleSeasons(w http.ResponseWriter, r *http.Request) {
	p, ok := agentStore.pathOf(r.URL.Query().Get("id"))
	if !ok || !s.inRoots(p) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "не найдено"})
		return
	}
	dirs := seasonDirs(p)
	out := make([]map[string]any, 0, len(dirs))
	for d, n := range dirs {
		rec := s.titles.get(d)
		name := filepath.Base(d)
		if m := s.meta.title(d); m != "" {
			name = m
		}
		out = append(out, map[string]any{"id": s.remember(d), "name": name, "number": n,
			"year": rec.Year, "edited": rec.edited("year")})
	}
	sort.Slice(out, func(a, b int) bool { return out[a]["number"].(int) < out[b]["number"].(int) })
	writeJSON(w, http.StatusOK, map[string]any{"seasons": out})
}

// --- поиск по названию, вписанному руками ---

// searchTries — чем искать описание и постер: сначала названия, вписанные
// руками в «Переводах» (оригинал, потом языки), затем то, что видно в имени
// файла. Раздача бывает названа «FyP10C4 D WEB-DLRip (2024)» — по имени её не
// найти, а по «Furiosa» — сразу.
func (s *server) searchTries(p string, isDir bool, title string, year int) []titleTry {
	auto := titleTries(p, isDir, title, year)
	if s.titles == nil {
		return auto
	}
	r := s.titles.get(p)
	var manual []string
	if r.edited("orig") && r.Orig != "" {
		manual = append(manual, r.Orig)
	}
	langs := make([]string, 0, len(r.Names))
	for l := range r.Names {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	for _, l := range langs {
		if r.edited("name:"+l) && r.Names[l] != "" {
			manual = append(manual, r.Names[l])
		}
	}
	if len(manual) == 0 {
		return auto
	}
	if inf, ok := readInfo(p); ok && inf.Year > 0 {
		year = inf.Year
	}
	out := []titleTry{}
	seen := map[string]bool{}
	for _, t := range manual {
		if k := normTitle(t); !seen[k] {
			seen[k] = true
			out = append(out, titleTry{title: t, year: year})
		}
	}
	for _, t := range auto {
		if k := normTitle(t.title); !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

// titleEditWG — фоновые поиски после правки названия (тесты ждут их).
var titleEditWG sync.WaitGroup

// findByManualTitle — название вписали руками, а описания у плитки нет (или
// оно без записи Wikidata): в фоне ищем описание и постер по этому названию,
// забыв прошлые неудачи, и по найденной записи — названия на остальных языках.
func (s *server) findByManualTitle(p string) {
	if inf, ok := readInfo(p); ok && inf.QID != "" {
		return
	}
	id := s.remember(p)
	titleEditWG.Add(1)
	go func() {
		defer titleEditWG.Done()
		posters := filepath.Join(s.cfg.cache, "posters")
		_ = os.Remove(filepath.Join(posters, id+".miss"))
		_ = os.Remove(filepath.Join(posters, id+".info.miss"))
		if found, err := s.lookupInfo(p); err == nil {
			if old, ok := readInfo(p); ok {
				found = mergeRefetch(old, found)
			}
			if !exists(p) { // пока искали, унесли в корзину или переименовали
				return
			}
			if err := writeInfo(p, found); err == nil {
				_ = s.ensureTitles(p, false)
			}
		} else {
			log.Printf("описание по названию из «Переводов» для %s: %v", p, err)
		}
		kind := "film"
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			kind = "series"
		}
		if _, err := s.ensurePoster(p, id, kind); err != nil {
			log.Printf("постер по названию из «Переводов» для %s: %v", p, err)
		}
	}()
}
