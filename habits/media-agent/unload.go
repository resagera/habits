package main

// Выгрузка фильмографий: по вечерам и ночам агент медленно обходит всех
// актёров медиатеки (состав с Q-id в описаниях фильмов, сериалов и аниме),
// берёт фильмографию каждого и складывает карточку на каждый найденный фильм
// и сериал в unload-films/<Q>.json рядом с people/.
//
// Источник один — Wikidata и Википедия, у них лимиты на частоту запросов.
// Поэтому обход нарочно медленный: запросы строго по одному, пауза между
// ними (unloadGap, у SPARQL — unloadSparqlGap), карточки пачками
// по 20 фильмов одним запросом, а не по три-четыре запроса на фильм, как у
// карточки на экране. Ответ «притормози» (429/503/403) — пауза на полчаса,
// повторный — вдвое дольше, до 6 часов; человек при этом не отмечается и
// будет взят снова.
//
// Обход идёт не в общем слоте задач агента (там ночные работы и ручные
// задачи), а сам по себе: он почти ничего не грузит, кроме сети, и многочасовой
// проход не должен держать перекодирование. Окно — своё (по умолчанию
// 20:00–07:00), кнопка «Сейчас» гонит проход вне окна до конца. Обойдённый
// человек не трогается 90 дней, потом берётся заново — ради новых ролей.
// Уже выгруженная карточка в сеть не ходит снова, только запоминает, через
// кого ещё нашлась (from).
//
// В копию разметки unload-films не входит: это десятки тысяч файлов, и они
// собираются заново сами.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	unloadDirName  = "unload-films"
	unloadRefresh  = 90 * 24 * time.Hour
	unloadBatch    = 20 // записей Wikidata за запрос: со всеми свойствами пачка весит мегабайты
	unloadPauseMin = 30 * time.Minute
	unloadPauseMax = 6 * time.Hour
	unloadErrLimit = 5 // подряд неудач без «притормози» — тоже пауза
	unloadLabelCap = 200000
)

var (
	// сеть и темп; в тестах подменяются
	unloadGetFn     = func(u string, v any) error { return getJSONLimit(u, v, 16<<20) }
	unloadGap       = 2 * time.Second
	unloadSparqlGap = 8 * time.Second
	unloadSparqlFn  = func(q string) ([]byte, error) { return sparqlQueryWith(sparqlSlowHTTP, q) }

	errUnloadSlow = errors.New("источник просит притормозить")
)

type unloadConfig struct {
	Enabled bool   `json:"enabled"`
	From    string `json:"from"`
	To      string `json:"to"`
}

var unloadDefaults = unloadConfig{Enabled: true, From: "20:00", To: "07:00"}

func (c unloadConfig) inWindow(t time.Time) bool {
	return quietConfig{Enabled: c.Enabled, From: c.From, To: c.To}.inWindow(t)
}

// unloadCard — карточка фильма или сериала из фильмографии.
type unloadCard struct {
	QID         string       `json:"qid"`
	Kind        string       `json:"kind"` // film | series
	Title       string       `json:"title"`
	Orig        string       `json:"orig,omitempty"`
	Year        int          `json:"year,omitempty"`
	Released    string       `json:"released,omitempty"`
	Genres      []string     `json:"genres,omitempty"`
	Ratings     []infoRating `json:"ratings,omitempty"`
	Description string       `json:"description,omitempty"` // короткое описание Wikidata
	About       string       `json:"about,omitempty"`       // начало статьи Википедии
	Img         string       `json:"img,omitempty"`         // постер в статье (не скачан)
	Wiki        string       `json:"wiki,omitempty"`
	IMDb        string       `json:"imdb,omitempty"`
	Trailer     string       `json:"trailer,omitempty"`
	Links       []wlink      `json:"links,omitempty"`
	Cast        []castMember `json:"cast,omitempty"`
	From        []string     `json:"from"` // через каких наших актёров нашёлся
	At          int64        `json:"at"`
}

type unloadStore struct {
	mu         sync.Mutex
	path       string
	Cfg        unloadConfig     `json:"config"`
	People     map[string]int64 `json:"people"` // Q-id → когда обойдён
	Force      bool             `json:"force"`
	PauseUntil int64            `json:"pause_until"`
	Pauses     int              `json:"pauses"`
	Last       string           `json:"last"`
	Note       string           `json:"note"`
	running    bool
	labels     map[string]string // подписи жанров и актёров между людьми
}

type unloadView struct {
	Config     unloadConfig `json:"config"`
	Force      bool         `json:"force"`
	PauseUntil int64        `json:"pause_until"`
	Last       string       `json:"last"`
	Note       string       `json:"note"`
	Running    bool         `json:"running"`
	Now        bool         `json:"now"`   // окно идёт прямо сейчас
	Done       int          `json:"done"`  // людей обойдено (за 90 дней)
	Total      int          `json:"total"` // людей всего
	Cards      int          `json:"cards"` // карточек в unload-films
}

func newUnloadStore(cacheDir string) *unloadStore {
	u := &unloadStore{path: filepath.Join(cacheDir, "unload.json"), Cfg: unloadDefaults,
		People: map[string]int64{}, labels: map[string]string{}}
	if data, err := os.ReadFile(u.path); err == nil {
		_ = json.Unmarshal(data, u)
	}
	if u.People == nil {
		u.People = map[string]int64{}
	}
	return u
}

func (u *unloadStore) saveLocked() {
	if data, err := json.Marshal(u); err == nil {
		_ = writeAtomic(u.path, data)
	}
}

func (u *unloadStore) edit(fn func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fn()
	u.saveLocked()
}

func (u *unloadStore) config() unloadConfig {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.Cfg
}

func (u *unloadStore) setConfig(c unloadConfig) { u.edit(func() { u.Cfg = c }) }
func (u *unloadStore) setForce(on bool)         { u.edit(func() { u.Force = on }) }
func (u *unloadStore) note(s string)            { u.edit(func() { u.Note = s }) }

func (u *unloadStore) markDone(qid string) {
	u.edit(func() { u.People[qid] = time.Now().Unix(); u.Last = qid })
}

func (u *unloadStore) doneAt(qid string) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	if at := u.People[qid]; at != 0 {
		return time.Unix(at, 0)
	}
	return time.Time{}
}

func (u *unloadStore) view() unloadView {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := unloadView{Config: u.Cfg, Force: u.Force, PauseUntil: u.PauseUntil, Last: u.Last, Note: u.Note,
		Running: u.running, Now: u.Cfg.inWindow(time.Now())}
	for _, at := range u.People {
		if time.Since(time.Unix(at, 0)) < unloadRefresh {
			v.Done++
		}
	}
	return v
}

// pause — источник попросил притормозить: полчаса, потом вдвое дольше, до 6 ч.
func (u *unloadStore) pause(why string) time.Duration {
	var d time.Duration
	u.edit(func() {
		d = unloadPauseMin << min(u.Pauses, 4)
		if d > unloadPauseMax {
			d = unloadPauseMax
		}
		u.Pauses++
		u.PauseUntil = time.Now().Add(d).Unix()
		u.Note = fmt.Sprintf("%s — пауза до %s", why, time.Now().Add(d).Format("15:04"))
	})
	return d
}

func (s *server) unloadDir() string { return filepath.Join(s.cfg.cache, unloadDirName) }

func (s *server) unloadCardPath(qid string) string {
	return filepath.Join(s.unloadDir(), qid+".json")
}

// --- кого обходить ---

// unloadTargets — актёры медиатеки (Q-id из состава), которых ещё не обходили
// или обходили давно; сначала те, кто встречается у нас чаще.
func (s *server) unloadTargets() []string {
	count := map[string]int{}
	films, series, anime := s.rawVideoTiles()
	for _, t := range append(append(films, series...), anime...) {
		p, ok := agentStore.pathOf(t.ID)
		if !ok {
			continue
		}
		inf, ok := readInfo(p)
		if !ok {
			continue
		}
		seen := map[string]bool{}
		for _, c := range inf.Cast {
			if reQID.MatchString(c.QID) && !seen[c.QID] {
				seen[c.QID] = true
				count[c.QID]++
			}
		}
	}
	var out []string
	for q := range count {
		if at := s.unload.doneAt(q); at.IsZero() || time.Since(at) > unloadRefresh {
			out = append(out, q)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if count[out[a]] != count[out[b]] {
			return count[out[a]] > count[out[b]]
		}
		return out[a] < out[b]
	})
	return out
}

// --- проход ---

func (s *server) unloadWorker() {
	for {
		time.Sleep(time.Minute)
		s.unloadTick(context.Background(), time.Now())
	}
}

// unloadTick — пора ли идти: окно или «Сейчас», не на паузе, не идёт уже.
func (s *server) unloadTick(ctx context.Context, now time.Time) {
	u := s.unload
	u.mu.Lock()
	ok := (u.Force || u.Cfg.inWindow(now)) && now.Unix() >= u.PauseUntil && !u.running
	if ok {
		u.running = true
	}
	u.mu.Unlock()
	if !ok {
		return
	}
	defer func() { u.mu.Lock(); u.running = false; u.mu.Unlock() }()
	s.unloadPass(ctx)
}

// unloadPass идёт по людям, пока не кончится список, окно или терпение
// источника.
func (s *server) unloadPass(ctx context.Context) {
	u := s.unload
	targets := s.unloadTargets()
	if len(targets) == 0 {
		u.edit(func() { u.Force = false; u.Note = "все актёры обойдены" })
		return
	}
	fails := 0
	for i, q := range targets {
		if ctx.Err() != nil {
			return
		}
		u.mu.Lock()
		force, cfg := u.Force, u.Cfg
		u.mu.Unlock()
		if !force && !cfg.inWindow(time.Now()) {
			u.note(fmt.Sprintf("окно кончилось — осталось %d, продолжу с %s", len(targets)-i, cfg.From))
			return
		}
		u.note(fmt.Sprintf("идёт: %d из %d", i+1, len(targets)))
		err := s.unloadPerson(ctx, q)
		switch {
		case err == nil:
			fails = 0
			u.edit(func() { u.Pauses = 0 })
		case errors.Is(err, errUnloadSlow):
			d := u.pause("источник просит притормозить")
			log.Printf("выгрузка: %s на %s — пауза %s", err, q, d)
			return
		default:
			fails++
			log.Printf("выгрузка: %s не вышел: %v", q, err)
			if fails >= unloadErrLimit {
				u.pause(fmt.Sprintf("%d неудач подряд (%v)", fails, err))
				return
			}
		}
	}
	u.edit(func() { u.Force = false; u.Note = "проход закончен" })
}

// unloadSleep — пауза между запросами, прерываемая остановкой.
func unloadSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-time.After(d):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// unloadErr — отказ «притормози» отличаем от прочих сбоев.
func unloadErr(err error) error {
	if err == nil {
		return nil
	}
	m := err.Error()
	for _, code := range []string{"429", "503", "403", "Too Many"} {
		if strings.Contains(m, code) {
			return fmt.Errorf("%w: %v", errUnloadSlow, err)
		}
	}
	return err
}

// unloadGet — один запрос выгрузки: сначала пауза, потом сеть.
func unloadGet(ctx context.Context, u string, v any) error {
	if err := unloadSleep(ctx, unloadGap); err != nil {
		return err
	}
	return unloadErr(unloadGetFn(u, v))
}

// unloadPerson — фильмография человека и карточки всех его фильмов.
func (s *server) unloadPerson(ctx context.Context, qid string) error {
	rows, ok := s.filmographyCached(qid)
	if !ok {
		if err := unloadSleep(ctx, unloadSparqlGap); err != nil {
			return err
		}
		var err error
		if rows, err = s.filmographyFetch(qid, unloadSparqlFn); err != nil {
			return unloadErr(err)
		}
	}
	var need []filmRow
	for _, r := range rows {
		if !s.unloadAddFrom(r.QID, qid) {
			need = append(need, r)
		}
	}
	for i := 0; i < len(need); i += unloadBatch {
		if err := s.unloadCards(ctx, need[i:min(i+unloadBatch, len(need))], qid); err != nil {
			return err
		}
	}
	s.unload.markDone(qid)
	return nil
}

// unloadAddFrom — карточка уже есть: дописать, через кого ещё нашлась.
func (s *server) unloadAddFrom(film, person string) bool {
	path := s.unloadCardPath(film)
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var c unloadCard
	if json.Unmarshal(data, &c) != nil {
		return false // испорчена — соберём заново
	}
	if !contains(c.From, person) {
		c.From = append(c.From, person)
		if data, err := json.Marshal(c); err == nil {
			_ = writeAtomic(path, data)
		}
	}
	return true
}

type unloadEntity struct {
	wdEntity
	Labels map[string]struct {
		Value string `json:"value"`
	} `json:"labels"`
	Descriptions map[string]struct {
		Value string `json:"value"`
	} `json:"descriptions"`
}

func (e *unloadEntity) label(lang string) string { return strings.TrimSpace(e.Labels[lang].Value) }

// unloadCards — пачка до 20 фильмов: записи одним запросом, подписи жанров и
// актёров пачками по 50, начала статей по 20.
func (s *server) unloadCards(ctx context.Context, rows []filmRow, from string) error {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.QID
	}
	var res struct {
		Entities map[string]*unloadEntity `json:"entities"`
	}
	u := wikidataAPI + "action=wbgetentities&props=labels|descriptions|claims|sitelinks&languages=ru|en" +
		"&sitefilter=ruwiki|enwiki&ids=" + url.QueryEscape(strings.Join(ids, "|"))
	if err := unloadGet(ctx, u, &res); err != nil {
		return err
	}
	labels, err := s.unloadLabels(ctx, res.Entities)
	if err != nil {
		return err
	}
	wiki, err := unloadWiki(ctx, res.Entities)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.unloadDir(), 0o755); err != nil {
		return err
	}
	now := time.Now().Unix()
	for _, r := range rows {
		c := unloadCard{QID: r.QID, Kind: r.Kind, Title: r.Title, Year: r.Year, From: []string{from}, At: now}
		if e := res.Entities[r.QID]; e != nil && e.Claims != nil {
			e.wdEntity.labels = labels
			f := wfilmFromEntity(r.QID, r.Kind, &e.wdEntity)
			if t := e.label("ru"); t != "" {
				c.Title = t
			} else if t := e.label("en"); t != "" {
				c.Title = t
			}
			c.Orig = e.label("en")
			if f.Year != 0 {
				c.Year = f.Year
			}
			c.Released, c.Genres, c.Ratings = f.Released, f.Genres, f.Ratings
			c.Wiki, c.IMDb, c.Trailer, c.Links, c.Cast = f.Wiki, f.IMDb, f.Trailer, f.Links, f.Cast
			c.Description = upperFirst(strings.TrimSpace(e.Descriptions["ru"].Value))
		}
		if w, ok := wiki[r.QID]; ok {
			c.About, c.Img = w.About, w.Img
		}
		data, err := json.Marshal(c)
		if err != nil {
			continue
		}
		if err := writeAtomic(s.unloadCardPath(r.QID), data); err != nil {
			return err
		}
	}
	return nil
}

// unloadLabels — подписи жанров, актёров и критиков; уже известные между
// людьми не спрашиваем заново (состав у фильмов одного актёра пересекается).
func (s *server) unloadLabels(ctx context.Context, ents map[string]*unloadEntity) (map[string]string, error) {
	want := map[string]bool{}
	for _, e := range ents {
		for _, prop := range []string{"P136", "P161"} {
			for i, c := range e.Claims[prop] {
				if prop == "P161" && i >= castMax {
					break
				}
				if id := snakID(c.MainSnak); id != "" {
					want[id] = true
				}
			}
		}
		for _, c := range e.Claims["P444"] {
			for _, q := range c.Qualifiers["P447"] {
				if id := snakID(q); id != "" {
					want[id] = true
				}
			}
		}
	}
	u := s.unload
	u.mu.Lock()
	if len(u.labels) > unloadLabelCap {
		u.labels = map[string]string{}
	}
	var ask []string
	for id := range want {
		if _, ok := u.labels[id]; !ok {
			ask = append(ask, id)
		}
	}
	u.mu.Unlock()
	sort.Strings(ask)
	for i := 0; i < len(ask); i += 50 {
		chunk := ask[i:min(i+50, len(ask))]
		var res struct {
			Entities map[string]*unloadEntity `json:"entities"`
		}
		if err := unloadGet(ctx, wikidataAPI+"action=wbgetentities&props=labels&languages=ru|en&ids="+
			url.QueryEscape(strings.Join(chunk, "|")), &res); err != nil {
			return nil, err
		}
		u.mu.Lock()
		for _, id := range chunk {
			l := ""
			if e := res.Entities[id]; e != nil {
				if l = e.label("ru"); l == "" {
					l = e.label("en")
				}
			}
			u.labels[id] = l // и пустую: без подписи — не спрашивать снова
		}
		u.mu.Unlock()
	}
	out := make(map[string]string, len(want))
	u.mu.Lock()
	for id := range want {
		if l := u.labels[id]; l != "" {
			out[id] = l
		}
	}
	u.mu.Unlock()
	return out, nil
}

// unloadWiki — начало статьи и постер: из русской Википедии, а без русской
// статьи или постера в ней — постер из английской.
func unloadWiki(ctx context.Context, ents map[string]*unloadEntity) (map[string]filmCard, error) {
	ru, en := map[string]string{}, map[string]string{}
	for q, e := range ents {
		if t := e.Sitelinks["ruwiki"].Title; t != "" {
			ru[t] = q
		}
		if t := e.Sitelinks["enwiki"].Title; t != "" {
			en[t] = q
		}
	}
	out := map[string]filmCard{}
	fetch := func(lang string, byTitle map[string]string, extracts bool) error {
		titles := make([]string, 0, len(byTitle))
		for t := range byTitle {
			titles = append(titles, t)
		}
		sort.Strings(titles)
		for i := 0; i < len(titles); i += wikiBatch {
			var raw json.RawMessage
			if err := unloadGet(ctx, wikiCardsURL(lang, titles[i:min(i+wikiBatch, len(titles))], extracts), &raw); err != nil {
				return err
			}
			for q, c := range cardsFromWiki(raw, byTitle) {
				cur := out[q]
				if extracts && c.About != "" {
					cur.About = c.About
				}
				if cur.Img == "" {
					cur.Img = c.Img
				}
				out[q] = cur
			}
		}
		return nil
	}
	if err := fetch("ru", ru, true); err != nil {
		return nil, err
	}
	noImg := map[string]string{}
	for t, q := range en {
		if out[q].Img == "" {
			noImg[t] = q
		}
	}
	if err := fetch("en", noImg, false); err != nil {
		return nil, err
	}
	return out, nil
}

// --- API ---

func (s *server) unloadState() unloadView {
	v := s.unload.view()
	v.Total = v.Done + len(s.unloadTargets())
	if entries, err := os.ReadDir(s.unloadDir()); err == nil {
		v.Cards = len(entries)
	}
	return v
}

// GET /api/admin/unload
func (s *server) adminUnload(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.unloadState())
}

// PUT /api/admin/unload {enabled, from, to}
func (s *server) adminUnloadSet(w http.ResponseWriter, r *http.Request) {
	var cfg unloadConfig
	if !decodeBody(w, r, &cfg) {
		return
	}
	if hhmm(cfg.From) < 0 || hhmm(cfg.To) < 0 || cfg.From == cfg.To {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "часы — в виде 20:00, начало и конец разные"})
		return
	}
	s.unload.setConfig(cfg)
	log.Printf("админка: выгрузка фильмографий %s–%s, включена: %v", cfg.From, cfg.To, cfg.Enabled)
	s.adminUnload(w, r)
}

// POST /api/admin/unload/run {run} — «Сейчас»: пройти до конца вне окна
// (начнётся в течение минуты); run=false — снять, дальше только в окне. Пауза после «притормози» снимается тоже: кнопку жмут
// руками и понимают, что делают.
func (s *server) adminUnloadRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Run bool `json:"run"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	s.unload.edit(func() {
		s.unload.Force = req.Run
		if req.Run {
			s.unload.PauseUntil = 0
			s.unload.Note = "запущено вручную"
		} else {
			s.unload.Note = "остановлено вручную"
		}
	})
	s.adminUnload(w, r) // обходчик заглядывает раз в минуту — начнёт сам
}
