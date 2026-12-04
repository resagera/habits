package main

// Полная копия: что в неё класть (выбор в админке) и как её скачать.
//
// Выбор хранится списком УБРАННОГО (fullbackup.json в кэше): новая папка
// данных, которой ещё нет в списке, попадает в копию сама.

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	fullLinkTTL = 30 * time.Minute
	// старое место копий по умолчанию: копиям внутри копии не место, даже
	// если backup_dir с тех пор перенесли на другой диск
	fullOldBackups = "cache/backups"
)

var fullPartTitles = map[string]string{
	"bin":                "Агент и скрипты (~/bin: агент, yt-dlp, присмотр за дисками)",
	"config":             "Настройки (PIN, папки медиатеки) и служба systemd",
	"system":             "Системное: nginx, служба присмотра за дисками, fstab",
	"sidecars":           "Постеры и описания рядом с фильмами на дисках",
	"cache":              "Основные данные: «Продолжить», отметки заставок, избранное, ссылки, статистика, ключ подписи",
	"cache/transcoded":   "Перекодированное видео",
	"cache/trailers":     "Трейлеры",
	"cache/photos":       "Копии фото (соберутся заново при просмотре)",
	"cache/people":       "Актёры: фото и фильмографии",
	"cache/films":        "Карточки фильмов",
	"cache/frames":       "Кадры",
	"cache/plans":        "Планы",
	"cache/collections":  "Обложки подборок",
	"cache/posters":      "Постеры из интернета",
	"cache/app":          "Приложение для приставки (APK)",
	"cache/wfilms":       "Карточки фильмов из фильмографий",
	"cache/uploads":      "Недокачанные загрузки",
	"cache/unload-films": "Выгрузка фильмографий (карточки фильмов и сериалов)",
}

func fullPartTitle(key string) string {
	if t, ok := fullPartTitles[key]; ok {
		return t
	}
	return "Данные: " + strings.TrimPrefix(key, "cache/")
}

// fullCacheKey — к какой части копии относится путь внутри кэша.
func fullCacheKey(rel string, isDir bool) string {
	rel = filepath.ToSlash(rel)
	if rel == "." || rel == "" {
		return ""
	}
	if i := strings.Index(rel, "/"); i >= 0 {
		return "cache/" + rel[:i]
	}
	if isDir {
		return "cache/" + rel
	}
	return "cache"
}

func (s *server) fullConfPath() string { return filepath.Join(s.cfg.cache, "fullbackup.json") }

type fullConf struct {
	Exclude []string `json:"exclude"`
}

func (s *server) fullExclude() map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(s.fullConfPath())
	if err != nil {
		return out
	}
	var c fullConf
	if json.Unmarshal(data, &c) == nil {
		for _, k := range c.Exclude {
			out[k] = true
		}
	}
	return out
}

type fullPart struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Size     int64  `json:"size"`
	Files    int    `json:"files"`
	Included bool   `json:"included"`
}

// fullParts — из чего сейчас складывается копия и сколько весит каждая часть.
func (s *server) fullParts() []fullPart {
	ex := s.fullExclude()
	sizes := map[string]*fullPart{}
	part := func(k string) *fullPart {
		p := sizes[k]
		if p == nil {
			p = &fullPart{Key: k, Title: fullPartTitle(k), Included: !ex[k]}
			sizes[k] = p
		}
		return p
	}
	count := func(k, path string) {
		if st, err := os.Stat(path); err == nil && st.Mode().IsRegular() {
			p := part(k)
			p.Size += st.Size()
			p.Files++
		}
	}
	_, exe, binDir, unit := fullPaths()
	part("bin")
	for _, f := range fullBinFiles(binDir, exe) {
		count("bin", f[0])
	}
	part("config")
	if c := configPath(); c != "" {
		count("config", c)
	}
	count("config", unit)
	part("system")
	for _, x := range fullSystemFiles {
		count("system", x[0])
	}
	part("sidecars")
	for _, sc := range s.fullSidecars() {
		count("sidecars", sc)
	}
	part("cache")
	skip := filepath.Clean(s.backupDir())
	_ = filepath.WalkDir(s.cfg.cache, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == skip || strings.HasPrefix(p, skip+string(filepath.Separator)) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(s.cfg.cache, p)
		k := fullCacheKey(rel, d.IsDir())
		if k == "" || k == fullOldBackups {
			return nil
		}
		if d.IsDir() {
			part(k)
			return nil
		}
		if strings.HasSuffix(p, ".part") || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		count(k, p)
		return nil
	})
	out := make([]fullPart, 0, len(sizes))
	for _, p := range sizes {
		out = append(out, *p)
	}
	// сначала агент и настройки, потом данные — от тяжёлых к лёгким
	order := map[string]int{"bin": 0, "config": 1, "system": 2, "sidecars": 3, "cache": 4}
	sort.Slice(out, func(i, j int) bool {
		oi, iok := order[out[i].Key]
		oj, jok := order[out[j].Key]
		switch {
		case iok && jok:
			return oi < oj
		case iok != jok:
			return iok
		case out[i].Size != out[j].Size:
			return out[i].Size > out[j].Size
		}
		return out[i].Key < out[j].Key
	})
	return out
}

type fullFile struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	Time int64  `json:"time"`
}

func (s *server) fullFiles() []fullFile {
	names, _ := filepath.Glob(filepath.Join(s.fullBackupDir(), "habits-media-full-*.tar.gz"))
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	out := []fullFile{}
	for _, n := range names {
		if st, err := os.Stat(n); err == nil {
			out = append(out, fullFile{Name: filepath.Base(n), Size: st.Size(), Time: st.ModTime().Unix()})
		}
	}
	return out
}

// GET /api/admin/backup/full — части копии с весом и готовые копии.
func (s *server) adminFullInfo(w http.ResponseWriter, r *http.Request) {
	building := !fullMu.TryLock()
	if !building {
		fullMu.Unlock()
	}
	writeJSON(w, http.StatusOK, map[string]any{"parts": s.fullParts(), "files": s.fullFiles(),
		"dir": s.fullBackupDir(), "building": building, "backup": s.maint.get()})
}

// PUT /api/admin/backup/full {exclude:[...]} — что НЕ класть в копию.
func (s *server) adminFullSave(w http.ResponseWriter, r *http.Request) {
	var req fullConf
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "не разобрать запрос"})
		return
	}
	known := map[string]bool{}
	for _, p := range s.fullParts() {
		known[p.Key] = true
	}
	c := fullConf{Exclude: []string{}}
	for _, k := range req.Exclude {
		if known[k] {
			c.Exclude = append(c.Exclude, k)
			delete(known, k)
		}
	}
	sort.Strings(c.Exclude)
	data, _ := json.MarshalIndent(c, "", "  ")
	if err := writeAtomic(s.fullConfPath(), data); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.adminFullInfo(w, r)
}

// Скачивание. Браузер качает обычной ссылкой, а заголовок с PIN к ней не
// приложить — поэтому по PIN выдаётся одноразовый на полчаса адрес.
var fullLinks = struct {
	sync.Mutex
	m map[string]fullLink
}{m: map[string]fullLink{}}

type fullLink struct {
	name  string
	until time.Time
}

// POST /api/admin/backup/full/link {name} → {url}
func (s *server) adminFullLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	ok := false
	for _, f := range s.fullFiles() {
		ok = ok || f.Name == req.Name
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "нет такой копии"})
		return
	}
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	tok := hex.EncodeToString(b)
	now := time.Now()
	fullLinks.Lock()
	for k, v := range fullLinks.m {
		if now.After(v.until) {
			delete(fullLinks.m, k)
		}
	}
	fullLinks.m[tok] = fullLink{name: req.Name, until: now.Add(fullLinkTTL)}
	fullLinks.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"url": "api/backup/full/dl?t=" + tok})
}

// GET /api/backup/full/dl?t=… — сам архив. Ссылка живёт полчаса и
// выдерживает докачку (Range), чтобы оборванная загрузка не начиналась заново.
func (s *server) fullDownload(w http.ResponseWriter, r *http.Request) {
	fullLinks.Lock()
	l, ok := fullLinks.m[r.URL.Query().Get("t")]
	fullLinks.Unlock()
	if !ok || time.Now().After(l.until) {
		http.Error(w, "Ссылка устарела — возьмите новую в админке", http.StatusForbidden)
		return
	}
	f, err := os.Open(filepath.Join(s.fullBackupDir(), l.name))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+l.name+`"`)
	w.Header().Set("X-Accel-Buffering", "no") // nginx — не копить полгигабайта у себя
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, l.name, st.ModTime(), f)
}
