package main

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// bigPNG — картинка крупнее порога «подозрительно маленькая» у download.
func bigPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 96))
	for x := 0; x < 64; x++ {
		for y := 0; y < 96; y++ {
			v := uint32(x*7919+y*104729) * 2654435761 // шум: PNG не сожмётся в пару сотен байт
			img.Set(x, y, color.RGBA{uint8(v >> 24), uint8(v >> 16), uint8(v >> 8), 255})
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

// stubImageSources подменяет источники: каждый отдаёт свои картинки и
// запоминает, с чем его спросили.
func stubImageSources(t *testing.T, srcs ...imageSource) {
	t.Helper()
	saved := imageSourcesFn
	t.Cleanup(func() { imageSourcesFn = saved })
	imageSourcesFn = func(*server, string) []imageSource { return srcs }
}

var fakeMu sync.Mutex // источники спрашиваются параллельно

func fakeSource(name string, asked *[]string, urls ...string) imageSource {
	return imageSource{Name: name, Find: func(_ context.Context, q, kind string, year int) ([]imageCand, error) {
		fakeMu.Lock()
		*asked = append(*asked, kind+":"+q)
		fakeMu.Unlock()
		var out []imageCand
		for _, u := range urls {
			out = append(out, imageCand{URL: u, Thumb: u, Title: name + " " + q})
		}
		return out, nil
	}}
}

// Поиск картинок в интернете: запрос по умолчанию — название плитки, ответы
// всех источников вместе, повторы убраны, у каждой — откуда она.
func TestImageSearchMerges(t *testing.T) {
	s, film, _ := titlesSetup(t)
	var asked []string
	stubImageSources(t,
		fakeSource("IMDb", &asked, "https://a/1.jpg", "https://a/2.jpg"),
		fakeSource("iTunes", &asked, "https://a/2.jpg", "https://b/3.jpg"))
	code, out := adminCall(t, s, "GET", "/api/admin/imagesearch?id="+s.remember(film), testPin, nil)
	if code != 200 {
		t.Fatalf("поиск: %d %v", code, out)
	}
	if out["q"] != "Film" || out["kind"] != "film" {
		t.Fatalf("запрос по умолчанию: %v", out)
	}
	res := out["results"].([]any)
	if len(res) != 3 {
		t.Fatalf("ждали 3 картинки без повторов: %v", res)
	}
	if res[2].(map[string]any)["source"] != "iTunes" {
		t.Fatalf("источник: %v", res[2])
	}
	if len(asked) != 2 || asked[0] != "film:Film" {
		t.Fatalf("спрашивали: %v", asked)
	}
	// свой запрос
	asked = nil
	adminCall(t, s, "GET", "/api/admin/imagesearch?id="+s.remember(film)+"&q=Другое", testPin, nil)
	if asked[0] != "film:Другое" {
		t.Fatalf("свой запрос: %v", asked)
	}
}

// Альбом музыки ищется как музыка.
func TestImageSearchMusicKind(t *testing.T) {
	s, _, music, _ := looksServer(t)
	var asked []string
	stubImageSources(t, fakeSource("Deezer", &asked))
	code, out := adminCall(t, s, "GET", "/api/admin/imagesearch?id="+s.remember(filepath.Join(music, "Альбом")), testPin, nil)
	if code != 200 || out["kind"] != "music" || out["q"] != "Альбом" {
		t.Fatalf("музыка: %d %v", code, out)
	}
}

// Выбранная картинка скачивается и становится постером; адрес не из выдачи
// агент качать не станет.
func TestImagePickFromSearch(t *testing.T) {
	s, film, _ := titlesSetup(t)
	pic := bigPNG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pic)
	}))
	defer srv.Close()
	var asked []string
	stubImageSources(t, fakeSource("IMDb", &asked, srv.URL+"/poster.png"))
	id := s.remember(film)
	if code, out := adminCall(t, s, "POST", "/api/admin/image?target=cover&id="+id, testPin,
		map[string]string{"url": srv.URL + "/poster.png"}); code != http.StatusBadRequest {
		t.Fatalf("адрес не из выдачи: %d %v", code, out)
	}
	adminCall(t, s, "GET", "/api/admin/imagesearch?id="+id, testPin, nil)
	if code, out := adminCall(t, s, "POST", "/api/admin/image?target=cover&id="+id, testPin,
		map[string]string{"url": srv.URL + "/poster.png"}); code != 200 {
		t.Fatalf("выбор: %d %v", code, out)
	}
	jpg := strings.TrimSuffix(film, filepath.Ext(film)) + ".jpg"
	if st, err := os.Stat(jpg); err != nil || st.Size() == 0 {
		t.Fatalf("постер не лёг рядом с фильмом: %v", err)
	}
	if !strings.Contains(tileByID(t, s, "/tv/api/catalog", "films", id)["poster"].(string), "&v=") {
		t.Fatal("ссылка на постер без версии — приставка покажет старый")
	}
}

// Живой прогон источников: POSTER_LIVE=1 go test -run TestImageSearchLive -v
func TestImageSearchLive(t *testing.T) {
	if os.Getenv("POSTER_LIVE") == "" {
		t.Skip("POSTER_LIVE не задан")
	}
	s := &server{cfg: config{}}
	for _, c := range []struct{ q, kind string }{{"Furiosa", "film"}, {"Dexter", "series"}, {"Daft Punk Discovery", "music"}} {
		for _, src := range imageSourcesFn(s, c.kind) {
			got, err := src.Find(context.Background(), c.q, c.kind, 0)
			t.Logf("%s %s/%s: %d %v", c.q, c.kind, src.Name, len(got), err)
			if len(got) > 0 {
				t.Logf("   %s", got[0].URL)
			}
		}
	}
}

// Постер в WebP (так их хранит русская Википедия) переводится и ложится JPG.
func TestImagePickWebP(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "p.png")
	_ = os.WriteFile(src, bigPNG(t), 0o644)
	webp := filepath.Join(dir, "p.webp")
	if err := exec.Command("ffmpeg", "-v", "error", "-y", "-i", src, webp).Run(); err != nil {
		t.Skip("ffmpeg не умеет WebP:", err)
	}
	data, _ := os.ReadFile(webp)
	if len(data) < 1024 {
		t.Skip("WebP вышел слишком маленьким для download")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		_, _ = w.Write(data)
	}))
	defer srv.Close()
	s, film, _ := titlesSetup(t)
	var asked []string
	stubImageSources(t, fakeSource("Википедия RU", &asked, srv.URL+"/p.webp"))
	id := s.remember(film)
	adminCall(t, s, "GET", "/api/admin/imagesearch?id="+id, testPin, nil)
	if code, out := adminCall(t, s, "POST", "/api/admin/image?target=cover&id="+id, testPin,
		map[string]string{"url": srv.URL + "/p.webp"}); code != 200 {
		t.Fatalf("WebP: %d %v", code, out)
	}
	if !fileReady(strings.TrimSuffix(film, filepath.Ext(film)) + ".jpg") {
		t.Fatal("постер не лёг")
	}
}
