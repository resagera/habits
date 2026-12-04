package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// в тестах Wikidata и TVmaze не зовём: кому нужно — подменяет сам
func init() {
	titleFetchFn = func(string, []string) (string, map[string]string, error) {
		return "", nil, errors.New("сеть в тестах выключена")
	}
	seasonYearsFn = func(string, string) (map[int]int, error) {
		return nil, errors.New("сеть в тестах выключена")
	}
}

func TestStripYearSuffix(t *testing.T) {
	for in, want := range map[string]string{
		"Dexter (2006)":                       "Dexter",
		"How I Met Your Mother (2005 - 2014)": "How I Met Your Mother",
		"Utopia (2013) ":                      "Utopia",
		"Blade Runner 2049":                   "Blade Runner 2049",
		"Отчаянные домохозяйки (2004–2012) 576p": "Отчаянные домохозяйки (2004–2012) 576p",
		"Film [2020]": "Film",
	} {
		if got := stripYearSuffix(in); got != want {
			t.Errorf("%q → %q, ждали %q", in, got, want)
		}
	}
}

func TestSeasonNumber(t *testing.T) {
	for in, want := range map[string]int{
		"Season 01": 1, "Сезон 2": 2, "S03": 3, "4": 4, "House.M.D.s05.1080p": 5,
		"Серии": 1, "Без сезона": 0, "Extras": 0, "1080p": 0,
	} {
		if got := seasonNumber(in); got != want {
			t.Errorf("%q → %d, ждали %d", in, got, want)
		}
	}
}

// titlesSetup — фильм-файл и сериал с двумя сезонами, оба с Q-id.
func titlesSetup(t *testing.T) (s *server, film, show string) {
	s, _, films := plansServer(t)
	film = filepath.Join(films, "Film (2020).mkv")
	show = filepath.Join(films, "TheShow")
	for _, sd := range []string{"Season 01", "Season 02"} {
		_ = os.MkdirAll(filepath.Join(show, sd), 0o755)
		_ = os.WriteFile(filepath.Join(show, sd, "E01.mkv"), []byte("x"), 0o644)
	}
	_ = writeInfo(film, &itemInfo{Title: "Film", Year: 2019, QID: "Q1"})
	_ = writeInfo(show, &itemInfo{Title: "The Show", Year: 2006, QID: "Q2", IMDb: "tt1"})
	get(t, s, "/tv/api/catalog")
	return
}

func stubTitles(t *testing.T) *int {
	t.Helper()
	sf, ss := titleFetchFn, seasonYearsFn
	t.Cleanup(func() { titleFetchFn, seasonYearsFn = sf, ss })
	calls := 0
	titleFetchFn = func(qid string, langs []string) (string, map[string]string, error) {
		calls++
		switch qid {
		case "Q1":
			return "Film", map[string]string{"ru": "Фильм", "en": "Film"}, nil
		case "Q2":
			return "The Show", map[string]string{"ru": "Шоу"}, nil
		}
		return "", nil, errors.New("нет такой записи")
	}
	seasonYearsFn = func(imdb, title string) (map[int]int, error) {
		if imdb != "tt1" {
			t.Errorf("сезоны ищутся не по IMDb: %q %q", imdb, title)
		}
		return map[int]int{1: 2006, 2: 2007}, nil
	}
	return &calls
}

func tileByID(t *testing.T, s *server, url, section, id string) map[string]any {
	t.Helper()
	for _, x := range get(t, s, url)[section].([]any) {
		if m := x.(map[string]any); m["id"] == id {
			return m
		}
	}
	t.Fatalf("нет %s в %s", id, section)
	return nil
}

// Найденные названия видны на выбранном языке, всегда с годом; у кнопок
// сезонов — год сезона. Нет перевода — прежнее имя, но тоже с годом.
func TestTitlesFetchAndShow(t *testing.T) {
	s, film, show := titlesSetup(t)
	stubTitles(t)
	fid, sid := s.remember(film), s.remember(show)
	if code, out := adminCall(t, s, "PUT", "/api/admin/titles/langs", testPin, map[string]any{"langs": []string{"ru", "en"}}); code != 200 {
		t.Fatalf("языки: %d %v", code, out)
	}
	for _, id := range []string{fid, sid} {
		if code, out := adminCall(t, s, "POST", "/api/admin/titles/fetch", testPin, map[string]any{"id": id}); code != 200 {
			t.Fatalf("поиск: %d %v", code, out)
		}
	}
	if n := tileByID(t, s, "/tv/api/catalog?lang=ru", "films", fid)["name"]; n != "Фильм (2019)" {
		t.Fatalf("ru: %v", n)
	}
	if n := tileByID(t, s, "/tv/api/catalog?lang=en", "films", fid)["name"]; n != "Film (2019)" {
		t.Fatalf("en: %v", n)
	}
	sh := tileByID(t, s, "/tv/api/catalog?lang=en", "series", sid)
	if sh["name"] != "TheShow (2006)" {
		t.Fatalf("без перевода — прежнее имя с годом: %v", sh["name"])
	}
	seasons := tileByID(t, s, "/tv/api/catalog?lang=ru", "series", sid)["seasons"].([]any)
	if y := seasons[1].(map[string]any)["year"]; y != 2007.0 {
		t.Fatalf("год сезона: %v", seasons)
	}
	// таблица админки
	code, out := adminCall(t, s, "GET", "/api/admin/titles?lang=ru", testPin, nil)
	if code != 200 {
		t.Fatalf("таблица: %d %v", code, out)
	}
	rows := map[string]map[string]any{}
	for _, x := range out["rows"].([]any) {
		m := x.(map[string]any)
		rows[m["id"].(string)] = m
	}
	if r := rows[fid]; r["orig"] != "Film" || r["title"] != "Фильм" || r["year"] != 2019.0 || r["section"] != "films" {
		t.Fatalf("строка фильма: %v", r)
	}
	if langs := out["langs"].([]any); len(langs) != 2 {
		t.Fatalf("языки: %v", langs)
	}
	if pub := get(t, s, "/tv/api/langs")["langs"].([]any); len(pub) != 2 || pub[0] != "ru" {
		t.Fatalf("языки для главной: %v", pub)
	}
}

// Правка руками не затирается повторным поиском; год правится в описании.
func TestTitlesEditKept(t *testing.T) {
	s, film, show := titlesSetup(t)
	calls := stubTitles(t)
	fid, sid := s.remember(film), s.remember(show)
	adminCall(t, s, "POST", "/api/admin/titles/fetch", testPin, map[string]any{"id": fid})
	for _, b := range []map[string]any{
		{"id": fid, "field": "name", "lang": "ru", "value": "Мой фильм"},
		{"id": fid, "field": "year", "value": "2021"},
		{"id": fid, "field": "orig", "value": "My Film"},
	} {
		if code, out := adminCall(t, s, "PUT", "/api/admin/titles", testPin, b); code != 200 {
			t.Fatalf("правка %v: %d %v", b, code, out)
		}
	}
	adminCall(t, s, "POST", "/api/admin/titles/fetch", testPin, map[string]any{"id": fid})
	if *calls != 2 {
		t.Fatalf("поиск по кнопке: %d", *calls)
	}
	if n := tileByID(t, s, "/tv/api/catalog?lang=ru", "films", fid)["name"]; n != "Мой фильм (2021)" {
		t.Fatalf("правка затёрта: %v", n)
	}
	if inf, _ := readInfo(film); inf.Year != 2021 {
		t.Fatalf("год в описании: %v", inf.Year)
	}
	if r := s.titles.get(film); r.Orig != "My Film" {
		t.Fatalf("оригинал: %+v", r)
	}
	// год сезона руками
	adminCall(t, s, "POST", "/api/admin/titles/fetch", testPin, map[string]any{"id": sid})
	code, out := adminCall(t, s, "GET", "/api/admin/titles/seasons?id="+sid, testPin, nil)
	if code != 200 || len(out["seasons"].([]any)) != 2 {
		t.Fatalf("сезоны: %d %v", code, out)
	}
	s2 := out["seasons"].([]any)[1].(map[string]any)
	if s2["year"] != 2007.0 {
		t.Fatalf("год сезона: %v", s2)
	}
	if code, out := adminCall(t, s, "PUT", "/api/admin/titles", testPin, map[string]any{"id": s2["id"], "field": "year", "value": "2008"}); code != 200 {
		t.Fatalf("год сезона руками: %d %v", code, out)
	}
	adminCall(t, s, "POST", "/api/admin/titles/fetch", testPin, map[string]any{"id": sid})
	seasons := tileByID(t, s, "/tv/api/catalog", "series", sid)["seasons"].([]any)
	if y := seasons[1].(map[string]any)["year"]; y != 2008.0 {
		t.Fatalf("год сезона затёрт: %v", y)
	}
}

// Что искать: не искали, сменилась запись Wikidata, добавили язык.
func TestTitleTargets(t *testing.T) {
	s, film, show := titlesSetup(t)
	stubTitles(t)
	if n := len(s.titleTargets()); n != 2 {
		t.Fatalf("сначала всё: %d", n)
	}
	for _, p := range []string{film, show} {
		if err := s.ensureTitles(p, false); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.titleTargets(); len(n) != 0 {
		t.Fatalf("после поиска: %v", n)
	}
	s.titles.setLangs([]string{"ru", "en"})
	if n := len(s.titleTargets()); n != 2 {
		t.Fatalf("новый язык: %d", n)
	}
	for _, p := range []string{film, show} {
		_ = s.ensureTitles(p, false)
	}
	_ = writeInfo(film, &itemInfo{Title: "Film", Year: 2019, QID: "Q9"})
	if n := s.titleTargets(); len(n) != 1 || n[0] != film {
		t.Fatalf("сменилась запись: %v", n)
	}
}

// Переименовали в админке — названия едут следом.
func TestTitlesMove(t *testing.T) {
	s, film, _ := titlesSetup(t)
	stubTitles(t)
	_ = s.ensureTitles(film, false)
	id := s.remember(film)
	if code, out := adminCall(t, s, "POST", "/api/admin/rename", testPin, map[string]any{"id": id, "name": "Other.mkv"}); code != 200 {
		t.Fatalf("переименование: %d %v", code, out)
	}
	if r := s.titles.get(filepath.Join(filepath.Dir(film), "Other.mkv")); r.Names["ru"] != "Фильм" {
		t.Fatalf("не переехало: %+v", r)
	}
}

// Подписи Wikidata бывают с уточнением, как у статей Википедии.
func TestCleanWikiTitle(t *testing.T) {
	for in, want := range map[string]string{
		"Искупление (фильм, 2007)":     "Искупление",
		"Вечеринка (сериал)":           "Вечеринка",
		"Монолог фармацевта (аниме)":   "Монолог фармацевта",
		"Utopia (British TV series)":   "Utopia",
		"Ускорение (фильм, 2024)":      "Ускорение",
		"Священная гора (1926)":        "Священная гора",
		"Pixar Short Films (Volume 1)": "Pixar Short Films (Volume 1)",
		"Начало":                       "Начало",
	} {
		if got := cleanWikiTitle(in); got != want {
			t.Errorf("%q → %q, ждали %q", in, got, want)
		}
	}
}
