package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Приложение на приставке сверяет свой versionCode с этим файлом, поэтому
// важны и 404 на пустом кэше (приложение должно молча не обновляться), и
// Cache-Control: сборки кладутся под одним именем.
func TestAppVersionFile(t *testing.T) {
	s, _ := testLibrary(t)

	req := httptest.NewRequest("GET", "/tv/app/habits-tv.json", nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("без выложенной сборки ждали 404, получили %d", rec.Code)
	}

	dir := filepath.Join(s.cfg.cache, "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{"versionCode":2,"versionName":"1.1","size":21492,"sha256":"deadbeef"}`
	if err := os.WriteFile(filepath.Join(dir, "habits-tv.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	req = httptest.NewRequest("GET", "/tv/app/habits-tv.json", nil)
	rec = httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d", rec.Code)
	}
	if got := rec.Body.String(); got != body {
		t.Fatalf("тело: %s", got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type: %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control: %q", cc)
	}
}

// APK раздаётся тем же кодом — проверяем, что заголовки для него не поехали.
func TestAppAPKHeaders(t *testing.T) {
	s, _ := testLibrary(t)
	dir := filepath.Join(s.cfg.cache, "app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "habits-tv.apk"), []byte("PK\x03\x04apk"), 0o644); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("HEAD", "/tv/app/habits-tv.apk", nil)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("код %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/vnd.android.package-archive" {
		t.Fatalf("Content-Type: %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="habits-tv.apk"` {
		t.Fatalf("Content-Disposition: %q", cd)
	}
}
