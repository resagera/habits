package main

// Фильм из фильмографии актёра, которого нет в медиатеке: карточка по записи
// Wikidata и что с ним можно сделать — в план, подробнее, трейлер, актёры,
// где посмотреть, ссылки на телефон.
//
// Сведения собираются один раз и лежат в кэше агента (wfilms/<qid>.json) две
// недели: фильмографию листают туда-сюда, а Wikidata отвечает не мгновенно.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type wlink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type wfilm struct {
	QID         string       `json:"qid"`
	Kind        string       `json:"kind"` // film | series
	Title       string       `json:"title"`
	Orig        string       `json:"orig,omitempty"` // английская подпись — для поиска постера и трейлера
	Year        int          `json:"year,omitempty"`
	Released    string       `json:"released,omitempty"`
	Genres      []string     `json:"genres,omitempty"`
	Ratings     []infoRating `json:"ratings,omitempty"`
	Description string       `json:"description,omitempty"`
	Wiki        string       `json:"wiki,omitempty"`
	IMDb        string       `json:"imdb,omitempty"`
	Cast        []castMember `json:"cast,omitempty"`
	Links       []wlink      `json:"links,omitempty"`
	Trailer     string       `json:"trailer,omitempty"` // id ролика YouTube из Wikidata (P1651)
	At          int64        `json:"at,omitempty"`
}

const wfilmTTL = 14 * 24 * time.Hour

// wfilmFetchFn — сведения о фильме по Q-id; в тестах подменяется.
var wfilmFetchFn = fetchWFilm

func fetchWFilm(qid, kind string) (*wfilm, error) {
	e, err := wikidataEntityFn(qid)
	if err != nil {
		return nil, err
	}
	f := wfilmFromEntity(qid, kind, e)
	labels := wikidataLabelsBoth(qid)
	f.Title, f.Orig = labels[0], labels[1]
	if f.Title == "" {
		f.Title = f.Orig
	}
	if lang, page := e.wikiPage(); page != "" {
		if extract, err := wikiSummary(lang, page); err == nil {
			f.Description = extract
		}
		if f.Title == "" {
			f.Title = cleanWikiTitle(page)
		}
	}
	if f.Title == "" {
		return nil, errors.New("у записи нет названия")
	}
	return f, nil
}

// wikidataLabelsBoth — подписи записи по-русски и по-английски.
func wikidataLabelsBoth(qid string) [2]string {
	var res struct {
		Entities map[string]struct {
			Labels map[string]struct {
				Value string `json:"value"`
			} `json:"labels"`
		} `json:"entities"`
	}
	var out [2]string
	if getJSON(wikidataAPI+"action=wbgetentities&props=labels&languages=ru|en&ids="+url.QueryEscape(qid), &res) == nil {
		l := res.Entities[qid].Labels
		out[0], out[1] = l["ru"].Value, l["en"].Value
	}
	return out
}

// wdString — строковое значение свойства (идентификаторы, адреса).
func (e *wdEntity) wdString(prop string) string {
	for _, c := range e.Claims[prop] {
		if c.Rank == "deprecated" {
			continue
		}
		var v string
		if json.Unmarshal(c.MainSnak.DataValue.Value, &v) == nil && v != "" {
			return v
		}
	}
	return ""
}

// где смотреть и читать: свойство Wikidata → ссылка
var wfilmLinkProps = []struct{ prop, name, pattern string }{
	{"P345", "IMDb", "https://www.imdb.com/title/%s/"},
	{"P2603", "Кинопоиск", "https://www.kinopoisk.ru/film/%s/"},
	{"P1874", "Netflix", "https://www.netflix.com/title/%s"},
	{"P9586", "Apple TV", "https://tv.apple.com/movie/%s"},
	{"P8055", "Prime Video", "https://www.primevideo.com/detail/%s"},
	{"P1258", "Rotten Tomatoes", "https://www.rottentomatoes.com/%s"},
	{"P6127", "Letterboxd", "https://letterboxd.com/film/%s/"},
	{"P856", "Официальный сайт", "%s"},
}

func wfilmFromEntity(qid, kind string, e *wdEntity) *wfilm {
	inf := &itemInfo{}
	e.fill(inf)
	f := &wfilm{QID: qid, Kind: kind, Year: inf.Year, Released: inf.Released, Genres: inf.Genres,
		Ratings: inf.Ratings, Cast: e.castFrom(), IMDb: e.wdString("P345"), Trailer: e.wdString("P1651"),
		At: time.Now().Unix()}
	for _, l := range wfilmLinkProps {
		if v := e.wdString(l.prop); v != "" {
			u := fmt.Sprintf(l.pattern, v)
			if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") {
				f.Links = append(f.Links, wlink{l.name, u})
			}
		}
	}
	for _, w := range []struct{ site, lang, name string }{{"ruwiki", "ru", "Википедия"}, {"enwiki", "en", "Википедия (англ.)"}} {
		if sl, ok := e.Sitelinks[w.site]; ok && sl.Title != "" {
			u := "https://" + w.lang + ".wikipedia.org/wiki/" + url.PathEscape(strings.ReplaceAll(sl.Title, " ", "_"))
			f.Links = append(f.Links, wlink{w.name, u})
			if f.Wiki == "" {
				f.Wiki = u
			}
		}
	}
	if f.Trailer != "" {
		f.Links = append(f.Links, wlink{"Трейлер на YouTube", "https://www.youtube.com/watch?v=" + url.QueryEscape(f.Trailer)})
	}
	return f
}

// --- кэш ---

var wfilmLocks sync.Map

func (s *server) wfilmPath(qid string) string {
	return filepath.Join(s.cfg.cache, "wfilms", qid+".json")
}

func (s *server) wfilm(qid, kind string) (*wfilm, error) {
	lock, _ := wfilmLocks.LoadOrStore(qid, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	if data, err := os.ReadFile(s.wfilmPath(qid)); err == nil {
		var f wfilm
		if json.Unmarshal(data, &f) == nil && time.Since(time.Unix(f.At, 0)) < wfilmTTL {
			return &f, nil
		}
	}
	infoSem <- struct{}{}
	f, err := wfilmFetchFn(qid, kind)
	<-infoSem
	if err != nil {
		return nil, err
	}
	if f.Kind == "" {
		f.Kind = kind
	}
	if f.At == 0 {
		f.At = time.Now().Unix()
	}
	if data, err := json.Marshal(f); err == nil {
		_ = os.MkdirAll(filepath.Dir(s.wfilmPath(qid)), 0o755)
		_ = writeAtomic(s.wfilmPath(qid), data)
	}
	return f, nil
}

func wfilmKind(k string) string {
	if k == "series" {
		return "series"
	}
	return "film"
}

// wfilmArgs — qid и вид из запроса (строка или тело).
func (s *server) wfilmFor(w http.ResponseWriter, qid, kind string) (*wfilm, bool) {
	if !reQID.MatchString(qid) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "неверный Q-id"})
		return nil, false
	}
	f, err := s.wfilm(qid, wfilmKind(kind))
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "сведения не нашлись: " + err.Error()})
		return nil, false
	}
	return f, true
}

// GET /api/wfilm?qid=&kind= — карточка фильма плюс отметки «у нас» и «в планах».
func (s *server) wfilmAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f, ok := s.wfilmFor(w, q.Get("qid"), q.Get("kind"))
	if !ok {
		return
	}
	rows := []filmRow{{QID: f.QID}}
	s.markFilms(rows, r)
	out := map[string]any{}
	b, _ := json.Marshal(f)
	_ = json.Unmarshal(b, &out)
	if rows[0].Have != "" {
		out["have"] = rows[0].Have
	}
	if rows[0].Plan != "" {
		out["plan"] = rows[0].Plan
	}
	out["poster"] = s.cfg.base + "/filmposter/" + f.QID
	writeJSON(w, http.StatusOK, out)
}

// --- в план ---

// POST /api/admin/plans/fromfilm {qid, kind} — план со сведениями фильма:
// название, год, описание, жанры, актёры — сразу; постер — в фоне.
func (s *server) adminPlanFromFilm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		QID  string `json:"qid"`
		Kind string `json:"kind"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "неверный запрос"})
		return
	}
	f, ok := s.wfilmFor(w, req.QID, req.Kind)
	if !ok {
		return
	}
	for _, p := range s.plans.all() {
		if p.Archived == 0 && p.Info != nil && p.Info.QID == f.QID {
			writeJSON(w, http.StatusOK, map[string]any{"plan": s.planOut(p), "existed": true})
			return
		}
	}
	kind := wfilmKind(req.Kind)
	if req.Kind == "anime" {
		kind = "anime"
	}
	inf := &itemInfo{Title: f.Title, Year: f.Year, Released: f.Released, Genres: f.Genres, Ratings: f.Ratings,
		Description: f.Description, IMDb: f.IMDb, Wiki: f.Wiki, QID: f.QID, Cast: f.Cast,
		CastAt: time.Now().Unix(), Fetched: time.Now().Unix()}
	for _, c := range f.Cast {
		if len(inf.Actors) < 12 {
			inf.Actors = append(inf.Actors, c.Name)
		}
	}
	query := f.Title
	if f.Year > 0 {
		query += " (" + strconv.Itoa(f.Year) + ")"
	}
	pl := s.plans.add(plan{Query: query, Kind: kind, Type: wfilmKind(f.Kind), Info: inf, State: "searching"})
	go s.planPosterForFilm(pl.ID, f)
	writeJSON(w, http.StatusOK, map[string]any{"plan": s.planOut(pl)})
}

// planPosterForFilm — постер плана: по английскому названию и году (IMDb
// ищет латиницей лучше), потом по русскому, потом карточка фильмографии.
func (s *server) planPosterForFilm(id string, f *wfilm) {
	defer s.plans.update(id, func(p *plan) { p.State = "" })
	posterSem <- struct{}{}
	var data []byte
	var ext string
	for _, n := range []string{f.Orig, f.Title} {
		if n == "" {
			continue
		}
		if d, e, err := findPosterFn(n, f.Year, wfilmKind(f.Kind), false); err == nil {
			data, ext = d, e
			break
		}
	}
	<-posterSem
	if data != nil {
		_, _ = s.addPlanPosterBytes(id, data, ext)
		return
	}
	if s.ensureFilmPoster(f.QID) {
		_, _ = s.addPlanPoster(id, s.filmPosterPath(f.QID))
	}
}

// --- на телефон ---

// POST /api/wfilm/send {qid, kind} — карточка фильма сообщением владельцу.
func (s *server) wfilmSend(w http.ResponseWriter, r *http.Request) {
	var req struct {
		QID  string `json:"qid"`
		Kind string `json:"kind"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "неверный запрос"})
		return
	}
	f, ok := s.wfilmFor(w, req.QID, req.Kind)
	if !ok {
		return
	}
	if err := s.notify(wfilmText(f)); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func wfilmText(f *wfilm) string {
	var b strings.Builder
	icon := "🎬"
	if f.Kind == "series" {
		icon = "📺"
	}
	b.WriteString(icon + " " + f.Title)
	if f.Year > 0 {
		b.WriteString(" (" + strconv.Itoa(f.Year) + ")")
	}
	if f.Orig != "" && f.Orig != f.Title {
		b.WriteString("\n" + f.Orig)
	}
	if len(f.Genres) > 0 {
		b.WriteString("\n" + strings.Join(f.Genres, ", "))
	}
	if f.Description != "" {
		d := []rune(f.Description)
		if len(d) > 600 {
			d = append(d[:600], '…')
		}
		b.WriteString("\n\n" + string(d))
	}
	if len(f.Cast) > 0 {
		var names []string
		for i, c := range f.Cast {
			if i >= 6 {
				break
			}
			names = append(names, c.Name)
		}
		b.WriteString("\n\nВ ролях: " + strings.Join(names, ", "))
	}
	if len(f.Links) > 0 {
		b.WriteString("\n")
		for _, l := range f.Links {
			b.WriteString("\n" + l.Name + ": " + l.URL)
		}
	}
	return b.String()
}

// --- трейлер ---
//
// Готового MP4 «видео со звуком» YouTube почти не отдаёт: только раздельные
// дорожки. Поэтому yt-dlp скачивает видео 720p (H.264 — его играет любая
// приставка) и звук — русский, если у ролика несколько дорожек, — и склеивает
// их в MP4 (ffmpeg). Это фоновая задача с этапами: страница опрашивает её и
// показывает, что происходит. Последние trailersKeep трейлеров лежат в кэше.
//
// Какой ролик брать: поиск YouTube на «… трейлер» отдаёт сначала официальные
// английские, поэтому ищем «… трейлер на русском» и «… русский трейлер» и
// выбираем по баллам (trailerScore): дубляж и «русский» выше, субтитры ниже
// дубляжа, обзоры, реакции и фанатские «концепты» — в конец.

const trailersKeep = 10

type ytHit struct {
	ID       string
	Title    string
	Duration int
}

// trailerSearchFn — кандидаты YouTube по запросу; trailerDownloadFn —
// скачать ролик в dst (MP4), сообщая ход. В тестах подменяются.
var (
	trailerSearchFn   = searchYouTube
	trailerDownloadFn = downloadYouTube
)

func searchYouTube(ctx context.Context, s *server, query string) ([]ytHit, error) {
	bin, err := s.ytdlpBin()
	if err != nil {
		return nil, err
	}
	out, err := exec.CommandContext(ctx, bin, "--flat-playlist", "--no-warnings",
		"--print", "%(id)s\t%(duration)s\t%(title)s", "ytsearch8:"+query).Output()
	if err != nil {
		return nil, fmt.Errorf("поиск на YouTube: %v", err)
	}
	var hits []ytHit
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.SplitN(strings.TrimSpace(l), "\t", 3)
		if len(f) != 3 || f[0] == "" {
			continue
		}
		d, _ := strconv.ParseFloat(f[1], 64)
		hits = append(hits, ytHit{ID: f[0], Duration: int(d), Title: f[2]})
	}
	return hits, nil
}

var (
	reTrailerDub   = regexp.MustCompile(`(?i)дубляж|дублир|\bdub\b|озвуч`)
	reTrailerRus   = regexp.MustCompile(`(?i)русск|на русском|\brus\b|\bru\b`)
	reTrailerSubs  = regexp.MustCompile(`(?i)субтитр|\bsub(s|titles)?\b`)
	reTrailerWord  = regexp.MustCompile(`(?i)трейлер|тизер|trailer|teaser`)
	reTrailerJunk  = regexp.MustCompile(`(?i)реакци|обзор|разбор|review|reaction|react|фанат|fan[ -]?made|концепт|concept|пародия|parody|\bai\b|нейросет|breakdown|explained|разбираем`)
	reTrailerWords = regexp.MustCompile(`[\p{L}\p{N}]{3,}`)
)

// trailerScore — насколько ролик похож на русский трейлер этого фильма.
func trailerScore(h ytHit, titles []string) int {
	t := h.Title
	score := 0
	if reTrailerDub.MatchString(t) {
		score += 4
	}
	if reTrailerRus.MatchString(t) {
		score += 3
	}
	if hasCyrillic(t) {
		score += 2
	}
	if reTrailerSubs.MatchString(t) && !reTrailerDub.MatchString(t) {
		score-- // английская речь с русскими субтитрами — хуже дубляжа
	}
	if reTrailerWord.MatchString(t) {
		score++
	}
	if reTrailerJunk.MatchString(t) {
		score -= 6
	}
	switch {
	case h.Duration > 0 && (h.Duration < 30 || h.Duration > 420):
		score -= 3
	case h.Duration >= 60 && h.Duration <= 240:
		score++ // обычная длина трейлера: не «расширенная версия» на пять минут
	}
	if titleMatch(h, titles) {
		score += 2
	}
	return score
}

// titleMatch — ролик про этот фильм: в названии есть хоть одно слово названия.
func titleMatch(h ytHit, titles []string) bool {
	low := strings.ToLower(h.Title)
	for _, title := range titles {
		for _, w := range reTrailerWords.FindAllString(strings.ToLower(title), -1) {
			if strings.Contains(low, w) {
				return true
			}
		}
	}
	return false
}

func pickTrailer(hits []ytHit, titles []string) (ytHit, bool) {
	best, bestScore := ytHit{}, -1<<30
	for _, h := range hits { // при равных баллах — что выше в поиске
		if !titleMatch(h, titles) {
			continue // ролик не про этот фильм
		}
		if sc := trailerScore(h, titles); sc > bestScore {
			best, bestScore = h, sc
		}
	}
	return best, best.ID != "" && bestScore > -3
}

// progress — этап и проценты (−1 — без процентов).
type trailerProgress func(stage string, pct float64)

func downloadYouTube(ctx context.Context, s *server, id, dst string, progress trailerProgress) error {
	bin, err := s.ytdlpBin()
	if err != nil {
		return err
	}
	tmp := dst + ".part.mp4"
	_ = os.Remove(tmp)
	format := "bv*[height<=720][vcodec^=avc1]+ba[language^=ru][ext=m4a]/bv*[height<=720][vcodec^=avc1]+ba[ext=m4a]/b[ext=mp4]"
	cmd := exec.CommandContext(ctx, bin, "--no-playlist", "--no-warnings", "--newline",
		"-f", format, "--merge-output-format", "mp4", "--max-filesize", "300M",
		"--progress-template", "download:@@%(info.format_id)s|%(progress.downloaded_bytes)s|%(progress.total_bytes)s|%(progress.total_bytes_estimate)s",
		"-o", tmp, "https://www.youtube.com/watch?v="+id)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	parts := []string{}
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 4096)
	for {
		n, rerr := stdout.Read(chunk)
		buf = append(buf, chunk[:n]...)
		for {
			i := strings.IndexByte(string(buf), '\n')
			if i < 0 {
				break
			}
			line := strings.TrimSpace(string(buf[:i]))
			buf = buf[i+1:]
			switch {
			case strings.HasPrefix(line, "@@"):
				f := strings.Split(strings.TrimPrefix(line, "@@"), "|")
				if len(f) < 4 {
					continue
				}
				if len(parts) == 0 || parts[len(parts)-1] != f[0] {
					parts = append(parts, f[0])
				}
				done, _ := strconv.ParseFloat(f[1], 64)
				total, _ := strconv.ParseFloat(f[2], 64)
				if total <= 0 {
					total, _ = strconv.ParseFloat(f[3], 64)
				}
				what := "Скачиваю видео"
				if len(parts) > 1 {
					what = "Скачиваю звук"
				}
				pct := -1.0
				if total > 0 {
					pct = done / total * 100
					what += fmt.Sprintf(" · %.0f из %.0f МБ", done/1e6, total/1e6)
				}
				progress(what, pct)
			case strings.Contains(line, "[Merger]"):
				progress("Склеиваю видео и звук", -1)
			}
		}
		if rerr != nil {
			break
		}
	}
	if err := cmd.Wait(); err != nil || !fileReady(tmp) {
		_ = os.Remove(tmp)
		if ctx.Err() != nil {
			return errors.New("отменено")
		}
		msg := strings.TrimSpace(stderr.String())
		if i := strings.LastIndex(msg, "\n"); i >= 0 {
			msg = msg[i+1:]
		}
		return fmt.Errorf("yt-dlp: %v %s", err, msg)
	}
	return os.Rename(tmp, dst)
}

func (s *server) trailerPath(qid string) string {
	return filepath.Join(s.cfg.cache, "trailers", qid+".mp4")
}

// --- задача «найти и скачать трейлер» ---

type trailerJob struct {
	mu     sync.Mutex
	Stage  string  `json:"stage"`
	Pct    float64 `json:"pct"` // −1 — без процентов
	Found  string  `json:"found,omitempty"`
	Error  string  `json:"error,omitempty"`
	Done   bool    `json:"done"`
	cancel context.CancelFunc
}

func (j *trailerJob) set(fn func(j *trailerJob)) {
	j.mu.Lock()
	fn(j)
	j.mu.Unlock()
}

func (j *trailerJob) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := map[string]any{"stage": j.Stage, "pct": j.Pct, "done": j.Done}
	if j.Found != "" {
		out["found"] = j.Found
	}
	if j.Error != "" {
		out["error"] = j.Error
	}
	return out
}

var (
	trailerJobsMu sync.Mutex
	trailerJobs   = map[string]*trailerJob{}
	trailerJobsWG sync.WaitGroup // тесты ждут фоновую работу
)

// startTrailer запускает поиск и скачивание (если ещё не идёт).
func (s *server) startTrailer(f *wfilm) *trailerJob {
	trailerJobsMu.Lock()
	defer trailerJobsMu.Unlock()
	if j := trailerJobs[f.QID]; j != nil {
		j.mu.Lock()
		running := !j.Done
		j.mu.Unlock()
		if running {
			return j
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	j := &trailerJob{Stage: "Ищу трейлер на YouTube", Pct: -1, cancel: cancel}
	trailerJobs[f.QID] = j
	trailerJobsWG.Add(1)
	go func() {
		defer trailerJobsWG.Done()
		defer cancel()
		err := s.runTrailer(ctx, f, j)
		j.set(func(j *trailerJob) {
			j.Done = true
			if err != nil {
				j.Error = err.Error()
			}
		})
		if err != nil {
			log.Printf("трейлер %s (%s): %v", f.Title, f.QID, err)
		}
	}()
	return j
}

func (s *server) runTrailer(ctx context.Context, f *wfilm, j *trailerJob) error {
	dst := s.trailerPath(f.QID)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	titles := []string{f.Title, f.Orig}
	var hits []ytHit
	seen := map[string]bool{}
	var lastErr error
	for _, q := range []string{f.Title + " трейлер на русском", f.Title + " русский трейлер дубляж"} {
		if f.Year > 0 {
			q = strings.Replace(q, " трейлер", " "+strconv.Itoa(f.Year)+" трейлер", 1)
		}
		found, err := trailerSearchFn(ctx, s, q)
		if err != nil {
			lastErr = err
			continue
		}
		for _, h := range found {
			if !seen[h.ID] {
				seen[h.ID] = true
				hits = append(hits, h)
			}
		}
		if best, ok := pickTrailer(hits, titles); ok && trailerScore(best, titles) >= 8 {
			break // русский дубляж нашёлся — второй запрос не нужен
		}
	}
	best, ok := pickTrailer(hits, titles)
	if !ok && f.Trailer != "" { // официальный ролик из Wikidata — хоть какой-то
		best, ok = ytHit{ID: f.Trailer, Title: f.Title + " — трейлер"}, true
	}
	if !ok {
		if lastErr != nil {
			return lastErr
		}
		return errors.New("на YouTube не нашлось")
	}
	j.set(func(j *trailerJob) { j.Found, j.Stage = best.Title, "Открываю ролик на YouTube" })
	err := trailerDownloadFn(ctx, s, best.ID, dst, func(stage string, pct float64) {
		j.set(func(j *trailerJob) { j.Stage, j.Pct = stage, pct })
	})
	if err != nil {
		return err
	}
	_ = os.WriteFile(dst+".title", []byte(best.Title), 0o644)
	s.pruneTrailers()
	return nil
}

// pruneTrailers оставляет trailersKeep последних показанных.
func (s *server) pruneTrailers() {
	dir := filepath.Dir(s.trailerPath("Q1"))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		at   time.Time
	}
	var list []item
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".mp4") || strings.HasSuffix(e.Name(), ".part.mp4") {
			continue
		}
		if fi, err := e.Info(); err == nil {
			list = append(list, item{filepath.Join(dir, e.Name()), fi.ModTime()})
		}
	}
	if len(list) <= trailersKeep {
		return
	}
	sort.Slice(list, func(a, b int) bool { return list[a].at.After(list[b].at) })
	for _, it := range list[trailersKeep:] {
		_ = os.Remove(it.path)
		_ = os.Remove(it.path + ".title")
	}
}

func (s *server) trailerReady(qid string) (map[string]any, bool) {
	dst := s.trailerPath(qid)
	if !fileReady(dst) {
		return nil, false
	}
	now := time.Now()
	_ = os.Chtimes(dst, now, now) // свежий — дольше проживёт в кэше
	title, _ := os.ReadFile(dst + ".title")
	return map[string]any{"done": true, "title": strings.TrimSpace(string(title)),
		"url": s.cfg.base + "/trailer/" + qid + "?k=" + s.sign(qid)}, true
}

// GET /api/wfilm/trailer?qid=&kind= — трейлер готов: ссылка; нет — запустить
// поиск и скачивание и вернуть этап. Страница спрашивает снова, пока не done.
func (s *server) wfilmTrailer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	qid := q.Get("qid")
	if out, ok := s.trailerReady(qid); ok {
		writeJSON(w, http.StatusOK, out)
		return
	}
	trailerJobsMu.Lock()
	j := trailerJobs[qid]
	trailerJobsMu.Unlock()
	if j != nil {
		snap := j.snapshot()
		if snap["done"] == true && snap["error"] != nil {
			if q.Get("retry") == "" {
				writeJSON(w, http.StatusOK, snap) // покажем ошибку один раз
				trailerJobsMu.Lock()
				delete(trailerJobs, qid)
				trailerJobsMu.Unlock()
				return
			}
		} else if snap["done"] != true {
			writeJSON(w, http.StatusOK, snap)
			return
		}
	}
	f, ok := s.wfilmFor(w, qid, q.Get("kind"))
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.startTrailer(f).snapshot())
}

// POST /api/wfilm/trailer/cancel?qid= — передумали ждать.
func (s *server) wfilmTrailerCancel(w http.ResponseWriter, r *http.Request) {
	trailerJobsMu.Lock()
	j := trailerJobs[r.URL.Query().Get("qid")]
	trailerJobsMu.Unlock()
	if j != nil && j.cancel != nil {
		j.cancel()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// GET /trailer/{qid}?k= — скачанный трейлер, с перемоткой (Range).
func (s *server) trailerStream(w http.ResponseWriter, r *http.Request) {
	qid := r.PathValue("qid")
	if !reQID.MatchString(qid) || !s.validKey(qid, r.URL.Query().Get("k")) {
		http.Error(w, "нет доступа", http.StatusForbidden)
		return
	}
	f := s.trailerPath(qid)
	if !fileReady(f) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	http.ServeFile(w, r, f)
}
