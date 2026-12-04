package main

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fullSetup — сервер с медиатекой, домом, настройками, службой и бинарником.
func fullSetup(t *testing.T) (*server, string, string) {
	t.Helper()
	s, film := peopleSetup(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	conf := filepath.Join(home, ".config", "habits-media-agent.conf")
	_ = os.MkdirAll(filepath.Dir(conf), 0o700)
	_ = os.WriteFile(conf, []byte("admin_pin = 1234\n"), 0o600)
	t.Setenv("MEDIA_CONFIG", conf)
	unit := filepath.Join(home, ".config", "systemd", "user", "habits-media-agent.service")
	_ = os.MkdirAll(filepath.Dir(unit), 0o755)
	_ = os.WriteFile(unit, []byte("[Service]\nExecStart=%h/bin/habits-media-agent\n"), 0o644)
	bin := filepath.Join(home, "bin")
	_ = os.MkdirAll(bin, 0o755)
	_ = os.WriteFile(filepath.Join(bin, "habits-media-agent"), []byte("ELF"), 0o755)
	_ = os.WriteFile(filepath.Join(bin, "habits-media-agent.prev"), []byte("old"), 0o755)
	_ = os.WriteFile(filepath.Join(bin, "yt-dlp_linux"), []byte("yt"), 0o755)
	saved := fullExeFn
	t.Cleanup(func() { fullExeFn = saved })
	fullExeFn = func() (string, error) { return filepath.Join(bin, "habits-media-agent"), nil }
	// данные агента: обычные, секрет, недописанное
	_ = os.WriteFile(filepath.Join(s.cfg.cache, "secret"), []byte("k"), 0o600)
	_ = os.MkdirAll(filepath.Join(s.cfg.cache, "transcoded"), 0o755)
	_ = os.WriteFile(filepath.Join(s.cfg.cache, "transcoded", "a.mp4"), []byte("mp4"), 0o644)
	_ = os.WriteFile(filepath.Join(s.cfg.cache, "transcoded", "b.mp4.part"), []byte("x"), 0o644)
	// спутники рядом с фильмом
	_ = os.WriteFile(strings.TrimSuffix(film, filepath.Ext(film))+".jpg", []byte("jpg"), 0o644)
	return s, film, home
}

func tarNames(t *testing.T, path string) map[string]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		name := h.Name[strings.Index(h.Name, "/")+1:]
		out[name] = string(data)
		if name == "install.sh" && h.Mode&0o100 == 0 {
			t.Errorf("install.sh не исполняемый: %o", h.Mode)
		}
	}
	return out
}

// Полная копия: всё, что нужно, чтобы поднять агент на чистой машине.
func TestFullBackupContents(t *testing.T) {
	s, film, home := fullSetup(t)
	s.cfg.backupDir = filepath.Join(t.TempDir(), "backups")
	path, size, err := s.makeFullBackup()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(filepath.Base(path), "habits-media-full-") || !strings.HasSuffix(path, ".tar.gz") ||
		filepath.Dir(path) != filepath.Join(s.cfg.backupDir, "full") || size <= 0 {
		t.Fatalf("архив: %s %d", path, size)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("права архива: %v", st.Mode())
	}
	got := tarNames(t, path)
	filmRel := strings.TrimPrefix(film, "/")
	for _, want := range []string{"install.sh", "ВОССТАНОВЛЕНИЕ.txt", "manifest.env",
		"home/bin/habits-media-agent", "home/bin/yt-dlp_linux", "home/config/habits-media-agent.conf",
		"home/systemd/habits-media-agent.service", "cache/secret", "cache/transcoded/a.mp4",
		"sidecars/" + strings.TrimSuffix(filmRel, filepath.Ext(filmRel)) + ".info.json",
		"sidecars/" + strings.TrimSuffix(filmRel, filepath.Ext(filmRel)) + ".jpg"} {
		if _, ok := got[want]; !ok {
			t.Errorf("нет %s", want)
		}
	}
	for _, not := range []string{"home/bin/habits-media-agent.prev", "cache/transcoded/b.mp4.part"} {
		if _, ok := got[not]; ok {
			t.Errorf("лишнее: %s", not)
		}
	}
	if !strings.Contains(got["install.sh"], "manifest.env") || !strings.Contains(got["ВОССТАНОВЛЕНИЕ.txt"], "install.sh") {
		t.Fatal("установщик или инструкция пустые")
	}
	m := got["manifest.env"]
	for _, want := range []string{"ORIG_HOME='" + home + "'", "CACHE='" + s.cfg.cache + "'",
		"BIN_DIR='" + filepath.Join(home, "bin") + "'", "CONF='"} {
		if !strings.Contains(m, want) {
			t.Errorf("в manifest.env нет %s:\n%s", want, m)
		}
	}
}

// Копия не попадает сама в себя, хранятся три последние.
func TestFullBackupKeepsThree(t *testing.T) {
	s, _, _ := fullSetup(t)
	s.cfg.backupDir = filepath.Join(s.cfg.cache, "backups") // внутри кэша — как по умолчанию
	full := filepath.Join(s.cfg.backupDir, "full")
	_ = os.MkdirAll(full, 0o700)
	for _, n := range []string{"20260101-0000", "20260108-0000", "20260115-0000"} {
		_ = os.WriteFile(filepath.Join(full, "habits-media-full-"+n+".tar.gz"), []byte("old"), 0o600)
	}
	path, _, err := s.makeFullBackup()
	if err != nil {
		t.Fatal(err)
	}
	for name := range tarNames(t, path) {
		if strings.HasPrefix(name, "cache/backups/") {
			t.Fatalf("копия внутри копии: %s", name)
		}
	}
	left, _ := filepath.Glob(filepath.Join(full, "habits-media-full-*.tar.gz"))
	if len(left) != 3 || exists(filepath.Join(full, "habits-media-full-20260101-0000.tar.gz")) {
		t.Fatalf("осталось: %v", left)
	}
}

// Раз в неделю; состояние видно в админке.
func TestFullBackupWeekly(t *testing.T) {
	s, _, _ := fullSetup(t)
	s.cfg.backupDir = filepath.Join(t.TempDir(), "b")
	if !s.fullBackupDue(time.Now()) {
		t.Fatal("ни одной копии — пора")
	}
	if _, err := s.runFullBackup(); err != nil {
		t.Fatal(err)
	}
	v := s.maint.get()
	if v.LastFull == 0 || v.LastFullSize <= 0 || !strings.HasPrefix(v.LastFullName, "habits-media-full-") {
		t.Fatalf("состояние: %+v", v)
	}
	if s.fullBackupDue(time.Now().Add(6*24*time.Hour)) || !s.fullBackupDue(time.Now().Add(7*24*time.Hour+time.Minute)) {
		t.Fatal("раз в неделю")
	}
	code, out := adminCall(t, s, "GET", "/api/admin/service", testPin, nil)
	if code != 200 || out["backup"].(map[string]any)["last_full_name"] == nil || out["full_dir"] == nil {
		t.Fatalf("админка: %d %v", code, out)
	}
}

// В админке можно убрать из полной копии тяжёлое: выбор хранится и действует
// и на кнопку, и на еженедельную сборку.
func TestFullBackupChooseParts(t *testing.T) {
	s, _, _ := fullSetup(t)
	s.cfg.backupDir = filepath.Join(t.TempDir(), "b")
	// копии, оставшиеся на старом месте по умолчанию, — не часть данных
	_ = os.MkdirAll(filepath.Join(s.cfg.cache, "backups"), 0o700)
	_ = os.WriteFile(filepath.Join(s.cfg.cache, "backups", "old.zip"), []byte("zip"), 0o600)
	code, out := adminCall(t, s, "GET", "/api/admin/backup/full", testPin, nil)
	if code != 200 {
		t.Fatalf("список частей: %d %v", code, out)
	}
	parts := map[string]map[string]any{}
	for _, p := range out["parts"].([]any) {
		m := p.(map[string]any)
		parts[m["key"].(string)] = m
	}
	for _, k := range []string{"bin", "config", "system", "sidecars", "cache", "cache/transcoded"} {
		if parts[k] == nil || parts[k]["included"] != true || parts[k]["title"] == "" {
			t.Fatalf("нет части %s: %v", k, out["parts"])
		}
	}
	if parts["cache/backups"] != nil {
		t.Fatal("старые копии предложены как часть данных")
	}
	if parts["cache/transcoded"]["size"].(float64) != 3 {
		t.Fatalf("вес перекодированного: %v", parts["cache/transcoded"])
	}
	code, out = adminCall(t, s, "PUT", "/api/admin/backup/full", testPin,
		map[string]any{"exclude": []string{"cache/transcoded", "sidecars", "bin", "чужое"}})
	if code != 200 {
		t.Fatalf("сохранить выбор: %d %v", code, out)
	}
	path, _, err := s.makeFullBackup()
	if err != nil {
		t.Fatal(err)
	}
	got := tarNames(t, path)
	for name := range got {
		if strings.HasPrefix(name, "cache/transcoded/") || strings.HasPrefix(name, "cache/backups/") || strings.HasPrefix(name, "sidecars/") || strings.HasPrefix(name, "home/bin/") {
			t.Errorf("убрано, а в архиве: %s", name)
		}
	}
	for _, want := range []string{"install.sh", "ВОССТАНОВЛЕНИЕ.txt", "cache/secret", "home/config/habits-media-agent.conf"} {
		if _, ok := got[want]; !ok {
			t.Errorf("нет %s", want)
		}
	}
	if !strings.Contains(got["manifest.env"], "SKIPPED='bin cache/transcoded sidecars'") {
		t.Errorf("manifest.env не говорит, что убрано:\n%s", got["manifest.env"])
	}
	if !strings.Contains(got["ВОССТАНОВЛЕНИЕ.txt"], "Перекодированное видео") {
		t.Errorf("инструкция не говорит, чего нет в копии")
	}
	// выбор лежит на диске — переживёт перезапуск; незнакомое отброшено
	if ex := s.fullExclude(); len(ex) != 3 || !ex["sidecars"] {
		t.Fatalf("выбор не сохранился: %v", ex)
	}
}

// Готовую копию можно скачать: по PIN выдаётся временная ссылка, браузер
// качает по ней обычной загрузкой.
func TestFullBackupDownload(t *testing.T) {
	s, _, _ := fullSetup(t)
	s.cfg.backupDir = filepath.Join(t.TempDir(), "b")
	path, size, err := s.makeFullBackup()
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(path)
	_, out := adminCall(t, s, "GET", "/api/admin/backup/full", testPin, nil)
	files := out["files"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["name"] != name || files[0].(map[string]any)["size"].(float64) != float64(size) {
		t.Fatalf("список копий: %v", files)
	}
	if code, _ := adminCall(t, s, "POST", "/api/admin/backup/full/link", testPin, map[string]string{"name": "../secret"}); code != 404 {
		t.Fatalf("чужой файл: %d", code)
	}
	if code, _ := adminCall(t, s, "POST", "/api/admin/backup/full/link", "0000", map[string]string{"name": name}); code != 401 {
		t.Fatalf("без PIN: %d", code)
	}
	code, out := adminCall(t, s, "POST", "/api/admin/backup/full/link", testPin, map[string]string{"name": name})
	url, _ := out["url"].(string)
	if code != 200 || !strings.HasPrefix(url, "api/backup/full/dl?t=") {
		t.Fatalf("ссылка: %d %v", code, out)
	}
	req := httptest.NewRequest("GET", "/tv/"+url, nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	want, _ := os.ReadFile(path)
	if rec.Code != 200 || rec.Body.Len() != len(want) ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), "attachment") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), name) {
		t.Fatalf("скачивание: %d, %d байт, %q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Disposition"))
	}
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest("GET", "/tv/api/backup/full/dl?t=подделка", nil))
	if rec.Code != 403 {
		t.Fatalf("поддельная ссылка: %d", rec.Code)
	}
}
