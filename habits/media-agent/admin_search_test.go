package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Раздача названа абракадаброй («FyP10C4 D WEB-DLRip (2024)»): название,
// вписанное руками в «Переводах», сразу идёт в поиск описания и постера —
// раньше имени файла.
func TestManualTitleFindsInfoAndPoster(t *testing.T) {
	s, _, films := plansServer(t)
	stubTitles(t)
	film := filepath.Join(films, "FyP10C4 D WEB-DLRip (2024).mp4")
	_ = os.WriteFile(film, []byte("x"), 0o644)
	get(t, s, "/tv/api/catalog")
	id := s.remember(film)

	var mu sync.Mutex
	var infoTitles, posterTitles []string
	si, sp := fetchInfoFn, findPosterFn
	t.Cleanup(func() { fetchInfoFn, findPosterFn = si, sp })
	fetchInfoFn = func(title string, year int, kind string) (*itemInfo, error) {
		mu.Lock()
		infoTitles = append(infoTitles, title)
		mu.Unlock()
		if title != "Furiosa" {
			return nil, errors.New("не нашлось")
		}
		return &itemInfo{Title: "Furiosa: A Mad Max Saga", Year: 2024, QID: "Q1", Description: "описание"}, nil
	}
	findPosterFn = func(title string, year int, kind string, strict bool) ([]byte, string, error) {
		mu.Lock()
		posterTitles = append(posterTitles, title)
		mu.Unlock()
		if title != "Furiosa" {
			return nil, "", errors.New("нет постера")
		}
		return pngBytes(t), ".png", nil
	}
	// постер по имени файла уже искали и не нашли — отметка «не нашёлся» на сутки
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", s.posterURL(id, "film"), nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("постер по абракадабре: %d", rec.Code)
	}

	if code, out := adminCall(t, s, "PUT", "/api/admin/titles", testPin,
		map[string]any{"id": id, "field": "orig", "value": "Furiosa"}); code != 200 {
		t.Fatalf("правка: %d %v", code, out)
	}
	titleEditWG.Wait()

	inf, ok := readInfo(film)
	if !ok || inf.QID != "Q1" || inf.Description != "описание" {
		t.Fatalf("описание по названию из «Переводов» не нашлось: %+v (искали %v)", inf, infoTitles)
	}
	if infoTitles[0] != "Furiosa" {
		t.Fatalf("первым искать вписанное руками, искали %v", infoTitles)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", s.posterURL(id, "film"), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("постер после правки: %d (искали %v)", rec.Code, posterTitles)
	}
	// нашлась запись Wikidata — подтянулись названия на языках
	if r := s.titles.get(film); r.Names["ru"] != "Фильм" {
		t.Fatalf("названия по найденной записи: %+v", r)
	}
	if n := tileByID(t, s, "/tv/api/catalog?lang=ru", "films", id)["name"]; n != "Фильм (2024)" {
		t.Fatalf("плитка: %v", n)
	}
}

// У фильма, который уже найден, правка названия описание не перезаписывает.
func TestManualTitleKeepsFoundInfo(t *testing.T) {
	s, film, _ := titlesSetup(t)
	stubTitles(t)
	called := false
	si := fetchInfoFn
	t.Cleanup(func() { fetchInfoFn = si })
	fetchInfoFn = func(string, int, string) (*itemInfo, error) {
		called = true
		return nil, errors.New("не нужно")
	}
	adminCall(t, s, "PUT", "/api/admin/titles", testPin,
		map[string]any{"id": s.remember(film), "field": "name", "lang": "ru", "value": "Мой фильм"})
	titleEditWG.Wait()
	if called {
		t.Fatal("у найденного фильма описание искать заново не нужно")
	}
}

// Строки «Переводов» несут названия на всех языках — по ним ищет поиск админки.
func TestAdminTitlesRowsAllNames(t *testing.T) {
	s, film, _ := titlesSetup(t)
	stubTitles(t)
	s.titles.setLangs([]string{"ru", "en"})
	_ = s.ensureTitles(film, false)
	_, out := adminCall(t, s, "GET", "/api/admin/titles?lang=ru", testPin, nil)
	for _, x := range out["rows"].([]any) {
		m := x.(map[string]any)
		if m["id"] != s.remember(film) {
			continue
		}
		names, _ := m["names"].(map[string]any)
		if names["ru"] != "Фильм" || names["en"] != "Film" {
			t.Fatalf("названия на всех языках: %v", m)
		}
		return
	}
	t.Fatal("нет строки фильма")
}

// Своя обложка у плейлиста: плитка получает постер, удаление плейлиста
// убирает и обложку.
func TestPlaylistCover(t *testing.T) {
	s, _, _, photo := looksServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/tv/api/playlists", strings.NewReader(`{"name":"Вечер"}`))
	req.Header.Set("Content-Type", "application/json")
	s.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("плейлист: %d %s", rec.Code, rec.Body.String())
	}
	pl := s.playlistTiles()[0]
	if pl.Poster != "" {
		t.Fatalf("без обложки постера нет: %+v", pl)
	}
	photoID := s.remember(filepath.Join(photo, "Свадьба", "IMG_2.jpg"))
	if code, out := adminCall(t, s, "POST", "/api/admin/image?target=cover&id="+pl.ID, testPin,
		map[string]string{"photo_id": photoID}); code != 200 {
		t.Fatalf("обложка: %d %v", code, out)
	}
	pl = s.playlistTiles()[0]
	if !strings.Contains(pl.Poster, "/poster/"+pl.ID) {
		t.Fatalf("плитка без обложки: %+v", pl)
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", pl.Poster, nil))
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("картинка: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if code, _ := adminCall(t, s, "DELETE", "/api/admin/image?target=cover&id="+pl.ID, testPin, nil); code != 200 {
		t.Fatalf("убрать обложку: %d", code)
	}
	if s.playlistTiles()[0].Poster != "" {
		t.Fatal("обложка осталась")
	}
	_, _ = adminCall(t, s, "POST", "/api/admin/image?target=cover&id="+pl.ID, testPin, map[string]string{"photo_id": photoID})
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("DELETE", "/tv/api/playlists/"+pl.ID, nil))
	if fileReady(s.playlistCoverPath(pl.ID)) {
		t.Fatal("после удаления плейлиста обложка лежит в кэше")
	}
}

// Справка отдаётся страницей админки.
func TestAdminHelp(t *testing.T) {
	s, _, _ := plansServer(t)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/tv/api/help", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "<section") {
		t.Fatalf("справка: %d", rec.Code)
	}
}
