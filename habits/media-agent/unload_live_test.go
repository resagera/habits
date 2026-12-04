package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// UNLOAD_LIVE=1 — выгрузка фильмографии одного актёра (Том Харди) из настоящих
// Wikidata и Википедии: разбор живых ответов, а не подменённых.
func TestUnloadLive(t *testing.T) {
	if os.Getenv("UNLOAD_LIVE") == "" {
		t.Skip("UNLOAD_LIVE не задан")
	}
	s, _ := peopleSetup(t)
	sg := unloadGetFn
	t.Cleanup(func() { unloadGetFn = sg })
	unloadGetFn = func(u string, v any) error { return getJSONLimit(u, v, 16<<20) }
	start := time.Now()
	if err := s.unloadPerson(context.Background(), "Q208026"); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(s.unloadDir(), "*.json"))
	t.Logf("карточек %d за %s", len(files), time.Since(start).Round(time.Second))
	full := 0
	for _, f := range files {
		c := readUnloadCard(t, s, filepath.Base(f[:len(f)-5]))
		if c.Year != 0 && len(c.Cast) > 0 && c.Orig != "" && (c.About != "" || c.Description != "") {
			full++
		}
	}
	t.Logf("полных (год, состав, англ. название, описание): %d", full)
	c := readUnloadCard(t, s, "Q25188") // «Начало»
	t.Logf("Начало: %+v", c)
	if c.Title == "" || c.Year != 2010 || len(c.Cast) == 0 || len(c.Genres) == 0 || c.About == "" || c.Img == "" {
		t.Fatalf("карточка «Начала» неполная")
	}
}
