package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Запись Wikidata о фильме, которого нет в медиатеке: из неё — название, год,
// жанры, ссылки «где посмотреть» и трейлер.
const wdFuriosa = `{
 "claims": {
  "P345":  [{"rank":"normal","mainsnak":{"datavalue":{"value":"tt12037194"}}}],
  "P2603": [{"rank":"normal","mainsnak":{"datavalue":{"value":"1318972"}}}],
  "P1874": [{"rank":"normal","mainsnak":{"datavalue":{"value":"81711539"}}}],
  "P856":  [{"rank":"normal","mainsnak":{"datavalue":{"value":"https://www.furiosamovie.com"}}}],
  "P1651": [{"rank":"normal","mainsnak":{"datavalue":{"value":"XJMuhwVlca4"}}}],
  "P577":  [{"rank":"normal","mainsnak":{"datavalue":{"value":{"time":"+2024-05-15T00:00:00Z","precision":11}}}}],
  "P136":  [{"rank":"normal","mainsnak":{"datavalue":{"value":{"id":"Q2484376"}}}}],
  "P161":  [{"rank":"normal","mainsnak":{"datavalue":{"value":{"id":"Q16759"}}}}]
 },
 "sitelinks": {"ruwiki": {"title": "Фуриоса: Хроники Безумного Макса"}, "enwiki": {"title": "Furiosa: A Mad Max Saga"}}
}`

func furiosaEntity(t *testing.T) *wdEntity {
	t.Helper()
	var e wdEntity
	if err := json.Unmarshal([]byte(wdFuriosa), &e); err != nil {
		t.Fatal(err)
	}
	e.labels = map[string]string{"Q2484376": "боевик", "Q16759": "Аня Тейлор-Джой"}
	return &e
}

func TestWFilmFromEntity(t *testing.T) {
	f := wfilmFromEntity("Q100361125", "film", furiosaEntity(t))
	if f.Year != 2024 || f.Released != "2024-05-15" || len(f.Genres) != 1 || f.Genres[0] != "боевик" {
		t.Fatalf("сведения: %+v", f)
	}
	if len(f.Cast) != 1 || f.Cast[0].QID != "Q16759" {
		t.Fatalf("состав: %+v", f.Cast)
	}
	if f.Trailer != "XJMuhwVlca4" || f.IMDb != "tt12037194" {
		t.Fatalf("трейлер и IMDb: %+v", f)
	}
	want := map[string]string{
		"IMDb":               "https://www.imdb.com/title/tt12037194/",
		"Кинопоиск":          "https://www.kinopoisk.ru/film/1318972/",
		"Netflix":            "https://www.netflix.com/title/81711539",
		"Официальный сайт":   "https://www.furiosamovie.com",
		"Википедия":          "https://ru.wikipedia.org/wiki/%D0%A4%D1%83%D1%80%D0%B8%D0%BE%D1%81%D0%B0:_%D0%A5%D1%80%D0%BE%D0%BD%D0%B8%D0%BA%D0%B8_%D0%91%D0%B5%D0%B7%D1%83%D0%BC%D0%BD%D0%BE%D0%B3%D0%BE_%D0%9C%D0%B0%D0%BA%D1%81%D0%B0",
		"Википедия (англ.)":  "https://en.wikipedia.org/wiki/Furiosa:_A_Mad_Max_Saga",
		"Трейлер на YouTube": "https://www.youtube.com/watch?v=XJMuhwVlca4",
	}
	got := map[string]string{}
	for _, l := range f.Links {
		got[l.Name] = l.URL
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("ссылка %s: %q, ждали %q", k, got[k], v)
		}
	}
}

// stubWFilm подменяет поиск сведений; считает обращения.
func stubWFilm(t *testing.T) *int {
	t.Helper()
	saved := wfilmFetchFn
	t.Cleanup(func() { wfilmFetchFn = saved })
	calls := 0
	var mu sync.Mutex
	wfilmFetchFn = func(qid, kind string) (*wfilm, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		if qid != "Q100361125" {
			return nil, errors.New("нет такой записи")
		}
		return &wfilm{QID: qid, Kind: kind, Title: "Фуриоса", Year: 2024, Description: "Предыстория",
			Genres: []string{"боевик"}, IMDb: "tt12037194",
			Cast:  []castMember{{Name: "Аня Тейлор-Джой", QID: "Q16759"}},
			Links: []wlink{{Name: "IMDb", URL: "https://www.imdb.com/title/tt12037194/"}}}, nil
	}
	return &calls
}

// Карточка: сведения из кэша агента, отметки «у нас» и «в планах».
func TestWFilmCardCachedAndMarked(t *testing.T) {
	s, _, _ := plansServer(t)
	calls := stubWFilm(t)
	out := get(t, s, "/tv/api/wfilm?qid=Q100361125&kind=film")
	if out["title"] != "Фуриоса" || out["year"] != 2024.0 || out["plan"] != nil {
		t.Fatalf("карточка: %v", out)
	}
	get(t, s, "/tv/api/wfilm?qid=Q100361125&kind=film")
	if *calls != 1 {
		t.Fatalf("второй раз — из кэша, а сходили %d раз", *calls)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/tv/api/wfilm?qid=nope", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("неверный Q-id: %d", rec.Code)
	}
}

// «В план» из фильмографии: сведения копируются в план сразу, второй раз
// тот же фильм план не дублирует.
func TestWFilmToPlan(t *testing.T) {
	s, _, _ := plansServer(t)
	stubWFilm(t)
	fakeSearch(t, func(string, string) bool { return false })
	code, out := adminCall(t, s, "POST", "/api/admin/plans/fromfilm", testPin, map[string]any{"qid": "Q100361125", "kind": "film"})
	if code != 200 {
		t.Fatalf("план: %d %v", code, out)
	}
	pl := out["plan"].(map[string]any)
	inf := pl["info"].(map[string]any)
	if inf["qid"] != "Q100361125" || inf["description"] != "Предыстория" || pl["query"] != "Фуриоса (2024)" || pl["kind"] != "film" {
		t.Fatalf("план без сведений: %v", pl)
	}
	waitPlans(t, s)
	code, out = adminCall(t, s, "POST", "/api/admin/plans/fromfilm", testPin, map[string]any{"qid": "Q100361125", "kind": "film"})
	if code != 200 || out["existed"] != true || len(plansList(t, s, "0")) != 1 {
		t.Fatalf("повтор: %d %v", code, out)
	}
	// теперь карточка знает, что фильм в планах
	if get(t, s, "/tv/api/wfilm?qid=Q100361125&kind=film")["plan"] == nil {
		t.Fatal("нет отметки «в планах»")
	}
	// без PIN — нельзя
	if code, _ := adminCall(t, s, "POST", "/api/admin/plans/fromfilm", "", map[string]any{"qid": "Q100361125"}); code == 200 {
		t.Fatal("план без PIN")
	}
}

// «На телефон»: владельцу уходит сообщение с названием, описанием и ссылками.
func TestWFilmSendToPhone(t *testing.T) {
	s, _, _ := plansServer(t)
	stubWFilm(t)
	var got map[string]string
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hub.Close()
	s.cfg.hub = "ws" + strings.TrimPrefix(hub.URL, "http") + "/socket"
	s.cfg.room = "room1"
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/tv/api/wfilm/send", strings.NewReader(`{"qid":"Q100361125","kind":"film"}`))
	req.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("отправка: %d %s", rec.Code, rec.Body.String())
	}
	if got["room"] != "room1" || !strings.Contains(got["text"], "Фуриоса (2024)") ||
		!strings.Contains(got["text"], "https://www.imdb.com/title/tt12037194/") || !strings.Contains(got["text"], "Аня Тейлор-Джой") {
		t.Fatalf("сообщение: %v", got)
	}
}

// Выбор ролика — на настоящей выдаче YouTube по «Дюне 3»: первым шёл
// официальный английский, а нужен русский дубляж.
func TestPickTrailerRussian(t *testing.T) {
	hits := []ytHit{
		{"jy7", "Dune: Part Three — Official Final Trailer (2026)", 169},
		{"yv5", "Dune: Part Three — Official Trailer 2 (2026)", 178},
		{"Hz7", "Дюна: Часть 3 — Новый Тизер Трейлер (4K Субтитры, 2026)", 71},
		{"rea", "Дюна 3 — реакция на русский трейлер (дубляж)", 900},
		{"xVS", "ДЮНА: ЧАСТЬ 3 Финальный Русский трейлер (4K Дубляж, 2026) Тимоти Шаламе", 169},
		{"nzy", "Дюна 3 — Русский трейлер (Дубляж, 2026) Расширенный", 326},
		{"vtG", "Дюна 3 — Русский трейлер (Дубляж, 2026)", 158},
		{"oth", "Аватар 3 — Русский трейлер (Дубляж, 2025)", 150},
	}
	best, ok := pickTrailer(hits, []string{"Дюна: Часть третья", "Dune: Part Three"})
	if !ok || best.ID != "xVS" {
		t.Fatalf("выбран %+v", best)
	}
	// русского нет — берём официальный, а не чужой фильм
	best, _ = pickTrailer(hits[:2], []string{"Дюна: Часть третья", "Dune: Part Three"})
	if best.ID != "jy7" {
		t.Fatalf("без русского: %+v", best)
	}
	if _, ok := pickTrailer([]ytHit{{"x", "Котики смешные — русский трейлер", 60}}, []string{"Дюна"}); ok {
		t.Fatal("чужой ролик не годится")
	}
}

func stubTrailer(t *testing.T, search func(q string) []ytHit, fail error) (*[]string, chan struct{}) {
	t.Helper()
	ss, sd := trailerSearchFn, trailerDownloadFn
	t.Cleanup(func() { trailerJobsWG.Wait(); trailerSearchFn, trailerDownloadFn = ss, sd })
	var mu sync.Mutex
	asked := []string{}
	gate := make(chan struct{})
	trailerSearchFn = func(_ context.Context, _ *server, q string) ([]ytHit, error) {
		mu.Lock()
		asked = append(asked, q)
		mu.Unlock()
		return search(q), nil
	}
	trailerDownloadFn = func(ctx context.Context, _ *server, id, dst string, progress trailerProgress) error {
		progress("Скачиваю видео · 1 из 2 МБ", 50)
		select {
		case <-gate:
		case <-ctx.Done():
			return errors.New("отменено")
		}
		if fail != nil {
			return fail
		}
		return os.WriteFile(dst, []byte(strings.Repeat("0123456789", 1000)), 0o644)
	}
	return &asked, gate
}

func waitTrailer(t *testing.T, s *server, cond func(map[string]any) bool) map[string]any {
	t.Helper()
	for i := 0; i < 300; i++ {
		out := get(t, s, "/tv/api/wfilm/trailer?qid=Q100361125&kind=film")
		if cond(out) {
			return out
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("не дождались")
	return nil
}

// Трейлер — фоновая задача: страница видит этапы и проценты, потом ссылку;
// ролик ищется «на русском»; второй раз — из кэша, с перемоткой.
func TestWFilmTrailer(t *testing.T) {
	s, _, _ := plansServer(t)
	stubWFilm(t)
	asked, gate := stubTrailer(t, func(q string) []ytHit {
		return []ytHit{{"en", "Фуриоса — Official Trailer", 150}, {"ru", "Фуриоса — Русский трейлер (Дубляж, 2024)", 150}}
	}, nil)
	first := get(t, s, "/tv/api/wfilm/trailer?qid=Q100361125&kind=film")
	if first["done"] == true || first["stage"] == "" {
		t.Fatalf("сразу — этап, а не готово: %v", first)
	}
	mid := waitTrailer(t, s, func(o map[string]any) bool { return o["pct"] == 50.0 })
	if mid["found"] != "Фуриоса — Русский трейлер (Дубляж, 2024)" || !strings.HasPrefix(mid["stage"].(string), "Скачиваю видео") {
		t.Fatalf("ход: %v", mid)
	}
	if len(*asked) != 1 || !strings.Contains((*asked)[0], "Фуриоса 2024 трейлер на русском") {
		t.Fatalf("искали: %v", *asked)
	}
	close(gate)
	out := waitTrailer(t, s, func(o map[string]any) bool { return o["done"] == true })
	u, _ := out["url"].(string)
	if !strings.Contains(u, "/trailer/Q100361125?k=") || out["title"] != "Фуриоса — Русский трейлер (Дубляж, 2024)" {
		t.Fatalf("готово: %v", out)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", u, nil)
	req.Header.Set("Range", "bytes=10-19")
	s.ServeHTTP(rec, req)
	body, _ := io.ReadAll(rec.Body)
	if rec.Code != http.StatusPartialContent || string(body) != "0123456789" {
		t.Fatalf("перемотка: %d %q", rec.Code, body)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/tv/trailer/Q100361125?k=bad", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("без подписи: %d", rec.Code)
	}
}

// Отмена прерывает скачивание; ошибка показывается, следующий запрос — заново.
func TestWFilmTrailerCancel(t *testing.T) {
	s, _, _ := plansServer(t)
	stubWFilm(t)
	stubTrailer(t, func(string) []ytHit { return []ytHit{{"ru", "Фуриоса — русский трейлер", 120}} }, nil)
	get(t, s, "/tv/api/wfilm/trailer?qid=Q100361125&kind=film")
	waitTrailer(t, s, func(o map[string]any) bool { return o["pct"] == 50.0 })
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("POST", "/tv/api/wfilm/trailer/cancel?qid=Q100361125", nil))
	if rec.Code != 200 {
		t.Fatalf("отмена: %d %s", rec.Code, rec.Body.String())
	}
	out := waitTrailer(t, s, func(o map[string]any) bool { return o["done"] == true })
	if out["error"] != "отменено" || out["url"] != nil {
		t.Fatalf("после отмены: %v", out)
	}
	if again := get(t, s, "/tv/api/wfilm/trailer?qid=Q100361125&kind=film"); again["done"] == true {
		t.Fatalf("после ошибки — новая попытка: %v", again)
	}
	// и её тоже отменим — иначе она ждала бы скачивания до конца теста
	s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/tv/api/wfilm/trailer/cancel?qid=Q100361125", nil))
}

// В кэше — не больше trailersKeep трейлеров, старые уходят.
func TestTrailersPruned(t *testing.T) {
	s, _, _ := plansServer(t)
	dir := filepath.Dir(s.trailerPath("Q1"))
	_ = os.MkdirAll(dir, 0o755)
	old := time.Now().Add(-time.Hour)
	for i := 0; i < trailersKeep+2; i++ {
		p := s.trailerPath("Q" + strconv.Itoa(i+1))
		_ = os.WriteFile(p, []byte("x"), 0o644)
		_ = os.Chtimes(p, old.Add(time.Duration(i)*time.Minute), old.Add(time.Duration(i)*time.Minute))
	}
	s.pruneTrailers()
	if fileReady(s.trailerPath("Q1")) || fileReady(s.trailerPath("Q2")) || !fileReady(s.trailerPath("Q12")) {
		t.Fatal("ушли не самые старые")
	}
}
