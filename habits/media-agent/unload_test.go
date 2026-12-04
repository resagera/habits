package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// unloadNet — подмена сети выгрузки: записи Wikidata, подписи и статьи
// Википедии по адресу запроса. Считает запросы.
type unloadNet struct {
	calls []string
	fail  error
}

func (n *unloadNet) get(u string, v any) error {
	n.calls = append(n.calls, u)
	if n.fail != nil {
		return n.fail
	}
	pu, _ := url.Parse(u)
	q := pu.Query()
	var body any
	switch {
	case strings.Contains(u, "wikidata.org") && strings.Contains(q.Get("props"), "claims"):
		ents := map[string]any{}
		for _, id := range strings.Split(q.Get("ids"), "|") {
			ents[id] = map[string]any{
				"labels":       map[string]any{"ru": map[string]string{"value": "Фильм " + id}, "en": map[string]string{"value": "Film " + id}},
				"descriptions": map[string]any{"ru": map[string]string{"value": "американский фильм"}},
				"sitelinks":    map[string]any{"ruwiki": map[string]string{"title": "Статья " + id}},
				"claims": map[string]any{
					"P577": []any{map[string]any{"rank": "normal", "mainsnak": map[string]any{"datavalue": map[string]any{
						"value": map[string]any{"time": "+2010-07-08T00:00:00Z", "precision": 11}}}}},
					"P136": []any{map[string]any{"rank": "normal", "mainsnak": map[string]any{"datavalue": map[string]any{
						"value": map[string]any{"id": "Q100"}}}}},
					"P161": []any{map[string]any{"rank": "normal", "mainsnak": map[string]any{"datavalue": map[string]any{
						"value": map[string]any{"id": "Q208026"}}}}},
				},
			}
		}
		body = map[string]any{"entities": ents}
	case strings.Contains(u, "wikidata.org"):
		ents := map[string]any{}
		for _, id := range strings.Split(q.Get("ids"), "|") {
			name := map[string]string{"Q100": "фантастика", "Q208026": "Том Харди"}[id]
			ents[id] = map[string]any{"labels": map[string]any{"ru": map[string]string{"value": name}}}
		}
		body = map[string]any{"entities": ents}
	case strings.Contains(u, "wikipedia.org"):
		var pages []any
		for _, t := range strings.Split(q.Get("titles"), "|") {
			pages = append(pages, map[string]any{"title": t, "extract": "О фильме «" + t + "».",
				"thumbnail": map[string]string{"source": "https://img/" + url.PathEscape(t) + ".jpg"}})
		}
		body = map[string]any{"query": map[string]any{"pages": pages}}
	default:
		return errors.New("неожиданный адрес " + u)
	}
	data, _ := json.Marshal(body)
	return json.Unmarshal(data, v)
}

func unloadSetup(t *testing.T) (*server, *unloadNet) {
	s, _, net := unloadSetupDir(t)
	return s, net
}

// unloadSetupDir — то же, плюс папка фильмов медиатеки.
func unloadSetupDir(t *testing.T) (*server, string, *unloadNet) {
	t.Helper()
	s, film := peopleSetup(t)
	net := &unloadNet{}
	sg, sp, sw, ss, su := unloadGetFn, sparqlFn, unloadGap, unloadSparqlGap, unloadSparqlFn
	t.Cleanup(func() { unloadGetFn, sparqlFn, unloadGap, unloadSparqlGap, unloadSparqlFn = sg, sp, sw, ss, su })
	unloadGetFn, unloadGap, unloadSparqlGap = net.get, 0, 0
	unloadSparqlFn = func(q string) ([]byte, error) { return sparqlFn(q) } // тесты подменяют sparqlFn
	body, err := os.ReadFile(filepath.Join("testdata", "sparql_person.json"))
	if err != nil {
		t.Fatal(err)
	}
	sparqlFn = func(string) ([]byte, error) { return body, nil }
	return s, filepath.Dir(film), net
}

func readUnloadCard(t *testing.T, s *server, qid string) unloadCard {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.cfg.cache, "unload-films", qid+".json"))
	if err != nil {
		t.Fatalf("карточки %s нет: %v", qid, err)
	}
	var c unloadCard
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// Фильмография актёра — карточка на каждый фильм и сериал в unload-films/.
func TestUnloadPersonSavesCards(t *testing.T) {
	s, net := unloadSetup(t)
	if err := s.unloadPerson(context.Background(), "Q208026"); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"Q25188", "Q16290", "Q189330", "Q555"} {
		readUnloadCard(t, s, q)
	}
	c := readUnloadCard(t, s, "Q16290")
	if c.Kind != "series" || c.Title != "Фильм Q16290" || c.Orig != "Film Q16290" || c.Year != 2010 ||
		c.Description != "Американский фильм" || !strings.Contains(c.About, "Статья Q16290") ||
		c.Img == "" || len(c.Genres) != 1 || c.Genres[0] != "фантастика" ||
		len(c.Cast) != 1 || c.Cast[0].Name != "Том Харди" || c.Wiki == "" ||
		len(c.From) != 1 || c.From[0] != "Q208026" || c.At == 0 {
		t.Fatalf("карточка: %+v", c)
	}
	if !s.unload.doneAt("Q208026").After(time.Now().Add(-time.Minute)) {
		t.Fatal("человек не отмечен обойдённым")
	}
	// 4 фильма — одна пачка записей, одна пачка подписей, одна пачка статей
	if len(net.calls) != 3 {
		t.Fatalf("запросов %d: %v", len(net.calls), net.calls)
	}
}

// Уже выгруженный фильм в сеть не ходит заново — только запоминает, через
// кого ещё он нашёлся.
func TestUnloadKeepsExistingCards(t *testing.T) {
	s, net := unloadSetup(t)
	if err := s.unloadPerson(context.Background(), "Q208026"); err != nil {
		t.Fatal(err)
	}
	net.calls = nil
	if err := s.unloadPerson(context.Background(), "Q1"); err != nil {
		t.Fatal(err)
	}
	if len(net.calls) != 0 {
		t.Fatalf("повторно в сеть: %v", net.calls)
	}
	if c := readUnloadCard(t, s, "Q25188"); strings.Join(c.From, ",") != "Q208026,Q1" {
		t.Fatalf("через кого: %v", c.From)
	}
}

// Источник просит притормозить — человек не отмечается, обход встаёт на паузу.
func TestUnloadBacksOffWhenThrottled(t *testing.T) {
	s, net := unloadSetup(t)
	net.fail = errors.New("HTTP 429")
	err := s.unloadPerson(context.Background(), "Q208026")
	if !errors.Is(err, errUnloadSlow) {
		t.Fatalf("ошибка: %v", err)
	}
	if !s.unload.doneAt("Q208026").IsZero() {
		t.Fatal("человек отмечен, хотя карточки не собраны")
	}
	sparqlFn = func(string) ([]byte, error) { return nil, errors.New("Wikidata SPARQL: 429 Too Many Requests") }
	if err := s.unloadPerson(context.Background(), "Q2"); !errors.Is(err, errUnloadSlow) {
		t.Fatalf("SPARQL 429: %v", err)
	}
	// проход целиком: после отказа — пауза, следующих в этот раз не берёт
	body, _ := os.ReadFile(filepath.Join("testdata", "sparql_person.json"))
	sparqlFn = func(string) ([]byte, error) { return body, nil }
	s.unload.setForce(true)
	s.unloadPass(context.Background())
	st := s.unload.view()
	if st.PauseUntil <= time.Now().Unix() || st.Done != 0 || !strings.Contains(st.Note, "пауза") {
		t.Fatalf("пауза: %+v", st)
	}
	// на паузе даже «Сейчас» не идёт, пока её не снимут кнопкой
	net.fail, net.calls = nil, nil
	s.unloadTick(context.Background(), time.Now())
	if len(net.calls) != 0 {
		t.Fatalf("на паузе пошёл: %v", net.calls)
	}
}

// Кого обходить: актёры медиатеки, сначала те, кто чаще встречается; недавно
// обойдённые пропускаются.
func TestUnloadTargets(t *testing.T) {
	s, films, _ := unloadSetupDir(t)
	other := filepath.Join(films, "Other (2021).mkv")
	_ = os.WriteFile(other, []byte("x"), 0o644)
	_ = writeInfo(other, &itemInfo{Title: "Other", CastAt: 1,
		Cast: []castMember{{"Кто-то", "Q5"}, {"Том Харди", "Q208026"}}})
	get(t, s, "/tv/api/catalog")
	got := s.unloadTargets()
	if strings.Join(got, ",") != "Q208026,Q5" {
		t.Fatalf("порядок: %v", got)
	}
	s.unload.markDone("Q208026")
	if got = s.unloadTargets(); strings.Join(got, ",") != "Q5" {
		t.Fatalf("после обхода: %v", got)
	}
}

// Окно часов: вне его обход не идёт, «Сейчас» — идёт.
func TestUnloadWindow(t *testing.T) {
	s, net := unloadSetup(t)
	s.unload.setConfig(unloadConfig{Enabled: true, From: "20:00", To: "07:00"})
	noon := time.Date(2026, 12, 4, 12, 0, 0, 0, time.Local)
	if s.unload.config().inWindow(noon) || !s.unload.config().inWindow(noon.Add(10*time.Hour)) {
		t.Fatal("окно 20:00–07:00")
	}
	s.unloadTick(context.Background(), noon)
	if len(net.calls) != 0 {
		t.Fatalf("днём пошёл: %v", net.calls)
	}
	s.unload.setForce(true)
	s.unloadTick(context.Background(), noon)
	if s.unload.doneAt("Q208026").IsZero() {
		t.Fatal("«Сейчас» не сработало")
	}
	if s.unload.view().Force {
		t.Fatal("после полного прохода «Сейчас» не снялось")
	}
}

func TestUnloadAdminAPI(t *testing.T) {
	s, _ := unloadSetup(t)
	code, out := adminCall(t, s, "GET", "/api/admin/unload", testPin, nil)
	if code != 200 || out["config"] == nil || out["total"].(float64) != 1 {
		t.Fatalf("состояние: %d %v", code, out)
	}
	code, out = adminCall(t, s, "PUT", "/api/admin/unload", testPin, map[string]any{"enabled": false, "from": "21:00", "to": "06:00"})
	if code != 200 || out["config"].(map[string]any)["from"] != "21:00" {
		t.Fatalf("часы: %d %v", code, out)
	}
	code, _ = adminCall(t, s, "PUT", "/api/admin/unload", testPin, map[string]any{"enabled": true, "from": "25:00", "to": "06:00"})
	if code != 400 {
		t.Fatalf("кривые часы: %d", code)
	}
	code, out = adminCall(t, s, "POST", "/api/admin/unload/run", testPin, map[string]any{"run": true})
	if code != 200 || out["force"] != true {
		t.Fatalf("сейчас: %d %v", code, out)
	}
}
