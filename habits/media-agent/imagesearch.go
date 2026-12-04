package main

// Поиск картинок в интернете для постера или обложки: админка показывает
// найденное сеткой, человек выбирает. Ночной автопоиск (ensurePoster) берёт
// первое попавшееся — здесь же видно всё, что нашли разные источники.
//
// Источники — без ключей и аккаунтов:
//   - IMDb (подсказки поиска) и TVmaze — постеры фильмов и сериалов;
//   - iTunes Search — постеры фильмов и обложки альбомов;
//   - Deezer — обложки альбомов;
//   - Википедия (ru/en) — картинки статей, там обычно постер;
//   - Wikimedia Commons и Openverse — свободные картинки (постеров мало,
//     зато находится то, чего нет в каталогах кино);
//   - SearXNG — «поиск по всему интернету», если в настройках агента указан
//     свой сервер (`searxng = http://127.0.0.1:8080`): у публичных JSON обычно
//     выключен.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type imageCand struct {
	URL    string `json:"url"`   // что скачать
	Thumb  string `json:"thumb"` // что показать в сетке
	Title  string `json:"title,omitempty"`
	Source string `json:"source"`
	W      int    `json:"w,omitempty"`
	H      int    `json:"h,omitempty"`
}

type imageSource struct {
	Name string
	Find func(ctx context.Context, q, kind string, year int) ([]imageCand, error)
}

// imageSourcesFn — какие источники спрашивать для этого вида; в тестах подменяется.
var imageSourcesFn = defaultImageSources

func defaultImageSources(s *server, kind string) []imageSource {
	var out []imageSource
	if s != nil && s.cfg.searxng != "" {
		base := s.cfg.searxng
		out = append(out, imageSource{"SearXNG", func(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
			return searxngImages(ctx, base, q, kind, year)
		}})
	}
	switch kind {
	case "music":
		out = append(out,
			imageSource{"Deezer", deezerAlbums},
			imageSource{"iTunes", itunesImages},
			imageSource{"Википедия", wikiImages("en")},
		)
	case "series":
		out = append(out,
			imageSource{"IMDb", imdbImages},
			imageSource{"TVmaze", tvmazeImages},
			imageSource{"Википедия RU", wikiImages("ru")},
			imageSource{"Википедия EN", wikiImages("en")},
			imageSource{"iTunes", itunesImages},
		)
	default:
		out = append(out,
			imageSource{"IMDb", imdbImages},
			imageSource{"Википедия RU", wikiImages("ru")},
			imageSource{"Википедия EN", wikiImages("en")},
			imageSource{"iTunes", itunesImages},
		)
	}
	return append(out,
		imageSource{"Commons", commonsImages},
		imageSource{"Openverse", openverseImages},
	)
}

const imagesPerSource = 8

// searchImages спрашивает все источники разом и складывает ответы в их порядке:
// сначала каталоги кино и музыки, свободные картинки — в конце.
func (s *server) searchImages(q, kind string, year int) ([]imageCand, []map[string]any) {
	srcs := imageSourcesFn(s, kind)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	got := make([][]imageCand, len(srcs))
	errs := make([]error, len(srcs))
	var wg sync.WaitGroup
	for i, src := range srcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = src.Find(ctx, q, kind, year)
		}()
	}
	wg.Wait()
	var out []imageCand
	seen := map[string]bool{}
	report := make([]map[string]any, 0, len(srcs))
	for i, src := range srcs {
		n := 0
		for _, c := range got[i] {
			if c.URL == "" || seen[c.URL] || n >= imagesPerSource {
				continue
			}
			if !strings.HasPrefix(c.URL, "https://") && !strings.HasPrefix(c.URL, "http://") {
				continue
			}
			seen[c.URL] = true
			if c.Thumb == "" {
				c.Thumb = c.URL
			}
			c.Source = src.Name
			out = append(out, c)
			n++
		}
		r := map[string]any{"name": src.Name, "count": n}
		if errs[i] != nil {
			r["error"] = errs[i].Error()
		}
		report = append(report, r)
	}
	return out, report
}

// --- что выдали — то и разрешено скачать ---

// Агент качает картинку только по адресу из недавней выдачи: иначе админка
// умела бы заставить его сходить по любому адресу (в том числе внутрь сети).
var (
	imageSeenMu sync.Mutex
	imageSeen   = map[string]time.Time{}
)

const imageSeenTTL = 2 * time.Hour

func rememberImages(cands []imageCand) {
	imageSeenMu.Lock()
	defer imageSeenMu.Unlock()
	now := time.Now()
	for u, at := range imageSeen {
		if now.Sub(at) > imageSeenTTL {
			delete(imageSeen, u)
		}
	}
	for _, c := range cands {
		imageSeen[c.URL] = now
	}
}

func imageAllowed(u string) bool {
	imageSeenMu.Lock()
	defer imageSeenMu.Unlock()
	at, ok := imageSeen[u]
	return ok && time.Since(at) < imageSeenTTL
}

// imageFromSearch скачивает выбранную картинку во временный файл.
func (s *server) imageFromSearch(u string) (string, func(), error) {
	noop := func() {}
	if !imageAllowed(u) {
		return "", noop, errors.New("этой картинки нет в последнем поиске — найдите заново")
	}
	data, ext, err := download(u)
	if err != nil {
		return "", noop, fmt.Errorf("не скачалась: %w", err)
	}
	tmp, err := os.CreateTemp(s.cfg.cache, ".web-*"+ext)
	if err != nil {
		return "", noop, err
	}
	cleanup := func() { _ = os.Remove(tmp.Name()) }
	_, err = tmp.Write(data)
	tmp.Close()
	if err != nil {
		cleanup()
		return "", noop, err
	}
	if ext != ".webp" {
		return tmp.Name(), cleanup, nil
	}
	// WebP (так хранит постеры русская Википедия) Go без сторонних
	// библиотек не читает — переводим в PNG ffmpeg'ом, он у агента и так есть
	out := strings.TrimSuffix(tmp.Name(), ext) + ".png"
	both := func() { cleanup(); _ = os.Remove(out) }
	if b, err := exec.Command("ffmpeg", "-v", "error", "-y", "-i", tmp.Name(), out).CombinedOutput(); err != nil {
		both()
		return "", noop, fmt.Errorf("WebP не перевёлся: %v %s", err, strings.TrimSpace(string(b)))
	}
	return out, both, nil
}

// --- запрос по умолчанию ---

// imageSearchDefaults — что и как искать для плитки, папки, плейлиста или
// плана: название (вписанное в «Переводах», из описания, из имени), вид и год.
func (s *server) imageSearchDefaults(id string) (q, kind string, year int, ok bool) {
	if c := s.colls.find(id); c != nil {
		return c.Name, "film", 0, true
	}
	if s.hasPlaylist(id) {
		s.playlists.mu.Lock()
		defer s.playlists.mu.Unlock()
		return s.playlists.find(id).Name, "music", 0, true
	}
	if pl, found := s.plans.find(id); found {
		kind = pl.Type
		if kind != "series" {
			kind = "film"
		}
		q = pl.Query
		if pl.Info != nil {
			if pl.Info.Title != "" {
				q = pl.Info.Title
			}
			year = pl.Info.Year
		}
		return q, kind, year, true
	}
	p, found := agentStore.pathOf(id)
	if !found || !s.inRoots(p) {
		return "", "", 0, false
	}
	st, err := os.Stat(p)
	if err != nil {
		return "", "", 0, false
	}
	lib := s.libraryOf(p).Kind
	if lib == "music" {
		name := filepath.Base(p)
		if !st.IsDir() {
			name = strings.TrimSuffix(name, filepath.Ext(name))
		}
		return name, "music", 0, true
	}
	kind = "film"
	if st.IsDir() {
		sub, vids, _ := dirContents(p)
		if hasSeasonDirs(sub) || len(vids) > 1 {
			kind = "series"
		}
	}
	q, year = cleanTitle(filepath.Base(p), !st.IsDir())
	if inf, ok := readInfo(p); ok {
		if inf.Title != "" {
			q = inf.Title
		}
		if inf.Year > 0 {
			year = inf.Year
		}
	}
	if r := s.titles.get(p); r.Orig != "" {
		q = r.Orig
	}
	return q, kind, year, true
}

// GET /api/admin/imagesearch?id=&q= — картинки из интернета для выбора.
func (s *server) adminImageSearch(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	q, kind, year, ok := s.imageSearchDefaults(id)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "не найдено"})
		return
	}
	if own := strings.TrimSpace(r.URL.Query().Get("q")); own != "" {
		q, year = own, 0
	}
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "пустой запрос"})
		return
	}
	res, report := s.searchImages(q, kind, year)
	rememberImages(res)
	writeJSON(w, http.StatusOK, map[string]any{"q": q, "kind": kind, "year": year,
		"results": res, "sources": report})
}

// --- источники ---

func getJSONCtx(ctx context.Context, u string, v any) error {
	type result struct{ err error }
	done := make(chan result, 1)
	go func() { done <- result{getJSON(u, v)} }()
	select {
	case r := <-done:
		return r.err
	case <-ctx.Done():
		return errors.New("не ответил вовремя")
	}
}

func imdbImages(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	query := strings.ToLower(q)
	if query == "" {
		return nil, errors.New("пустой запрос")
	}
	var res struct {
		D []struct {
			L   string `json:"l"`
			Y   int    `json:"y"`
			QID string `json:"qid"`
			I   struct {
				URL    string `json:"imageUrl"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			} `json:"i"`
		} `json:"d"`
	}
	u := "https://v2.sg.media-imdb.com/suggestion/" + url.PathEscape(string([]rune(query)[0])) + "/" + url.PathEscape(query) + ".json"
	if err := getJSONCtx(ctx, u, &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, d := range res.D {
		if d.I.URL == "" || d.QID == "" { // люди и прочее без вида
			continue
		}
		title := d.L
		if d.Y > 0 {
			title += " (" + strconv.Itoa(d.Y) + ")"
		}
		out = append(out, imageCand{
			URL:   reAmazonSize.ReplaceAllString(d.I.URL, "._V1_SX800_.jpg"),
			Thumb: reAmazonSize.ReplaceAllString(d.I.URL, "._V1_SX300_.jpg"),
			Title: title, W: d.I.Width, H: d.I.Height,
		})
	}
	return out, nil
}

func tvmazeImages(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	var res []struct {
		Show struct {
			Name      string `json:"name"`
			Premiered string `json:"premiered"`
			Image     *struct {
				Medium   string `json:"medium"`
				Original string `json:"original"`
			} `json:"image"`
		} `json:"show"`
	}
	if err := getJSONCtx(ctx, "https://api.tvmaze.com/search/shows?q="+url.QueryEscape(q), &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, x := range res {
		if x.Show.Image == nil || x.Show.Image.Original == "" {
			continue
		}
		title := x.Show.Name
		if len(x.Show.Premiered) >= 4 {
			title += " (" + x.Show.Premiered[:4] + ")"
		}
		out = append(out, imageCand{URL: x.Show.Image.Original, Thumb: x.Show.Image.Medium, Title: title})
	}
	return out, nil
}

func itunesImages(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	media, entity := "movie", "movie"
	switch kind {
	case "music":
		media, entity = "music", "album"
	case "series":
		media, entity = "tvShow", "tvSeason"
	}
	u := "https://itunes.apple.com/search?limit=10&media=" + media + "&entity=" + entity + "&term=" + url.QueryEscape(q)
	var res struct {
		Results []struct {
			TrackName      string `json:"trackName"`
			CollectionName string `json:"collectionName"`
			ArtistName     string `json:"artistName"`
			Artwork        string `json:"artworkUrl100"`
			Released       string `json:"releaseDate"`
		} `json:"results"`
	}
	if err := getJSONCtx(ctx, u, &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, x := range res.Results {
		if x.Artwork == "" {
			continue
		}
		title := x.TrackName
		if title == "" {
			title = x.CollectionName
		}
		if kind == "music" && x.ArtistName != "" {
			title = x.ArtistName + " — " + title
		}
		if len(x.Released) >= 4 {
			title += " (" + x.Released[:4] + ")"
		}
		// у Apple размер — в имени файла: 100x100bb → любой нужный
		out = append(out, imageCand{
			URL:   strings.Replace(x.Artwork, "100x100bb", "1000x1000bb", 1),
			Thumb: strings.Replace(x.Artwork, "100x100bb", "300x300bb", 1),
			Title: title,
		})
	}
	return out, nil
}

func deezerAlbums(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	var res struct {
		Data []struct {
			Title    string `json:"title"`
			CoverXL  string `json:"cover_xl"`
			CoverMed string `json:"cover_medium"`
			Artist   struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"data"`
	}
	if err := getJSONCtx(ctx, "https://api.deezer.com/search/album?limit=10&q="+url.QueryEscape(q), &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, x := range res.Data {
		if x.CoverXL == "" {
			continue
		}
		out = append(out, imageCand{URL: x.CoverXL, Thumb: x.CoverMed, Title: x.Artist.Name + " — " + x.Title, W: 1000, H: 1000})
	}
	return out, nil
}

// wikiImages — главные картинки статей: у фильма это почти всегда постер.
func wikiImages(lang string) func(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	return func(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
		hint := map[string]map[string]string{
			"ru": {"film": "фильм", "series": "сериал", "music": "альбом"},
			"en": {"film": "film", "series": "TV series", "music": "album"},
		}[lang][kind]
		query := strings.TrimSpace(q + " " + hint)
		if year > 0 {
			query += " " + strconv.Itoa(year)
		}
		u := "https://" + lang + ".wikipedia.org/w/api.php?action=query&format=json&generator=search" +
			"&gsrlimit=8&prop=pageimages&piprop=thumbnail|original&pithumbsize=300&pilicense=any&gsrsearch=" + url.QueryEscape(query)
		var res struct {
			Query struct {
				Pages map[string]struct {
					Index     int    `json:"index"`
					Title     string `json:"title"`
					Thumbnail struct {
						Source string `json:"source"`
					} `json:"thumbnail"`
					Original struct {
						Source string `json:"source"`
						Width  int    `json:"width"`
						Height int    `json:"height"`
					} `json:"original"`
				} `json:"pages"`
			} `json:"query"`
		}
		if err := getJSONCtx(ctx, u, &res); err != nil {
			return nil, err
		}
		out := make([]imageCand, 0, len(res.Query.Pages))
		order := make([]int, 0, len(res.Query.Pages))
		for _, p := range res.Query.Pages {
			src := p.Original.Source
			bare, _, _ := strings.Cut(strings.ToLower(src), "?")
			if src == "" || p.Original.Width*p.Original.Height > 25_000_000 || strings.HasSuffix(bare, ".svg") {
				src = p.Thumbnail.Source // огромные и векторные — уменьшенной копией
			}
			if src == "" {
				continue
			}
			out = append(out, imageCand{URL: src, Thumb: p.Thumbnail.Source, Title: p.Title,
				W: p.Original.Width, H: p.Original.Height})
			order = append(order, p.Index)
		}
		// страницы приходят словарём — вернуть порядок поиска
		for i := 1; i < len(out); i++ {
			for j := i; j > 0 && order[j] < order[j-1]; j-- {
				out[j], out[j-1] = out[j-1], out[j]
				order[j], order[j-1] = order[j-1], order[j]
			}
		}
		return out, nil
	}
}

func commonsImages(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	u := "https://commons.wikimedia.org/w/api.php?action=query&format=json&generator=search&gsrnamespace=6" +
		"&gsrlimit=10&prop=imageinfo&iiprop=url|size|mime&iiurlwidth=1000&gsrsearch=" + url.QueryEscape(q)
	var res struct {
		Query struct {
			Pages map[string]struct {
				Index     int    `json:"index"`
				Title     string `json:"title"`
				ImageInfo []struct {
					ThumbURL string `json:"thumburl"`
					Width    int    `json:"width"`
					Height   int    `json:"height"`
					Mime     string `json:"mime"`
				} `json:"imageinfo"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := getJSONCtx(ctx, u, &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, p := range res.Query.Pages {
		if len(p.ImageInfo) == 0 {
			continue
		}
		ii := p.ImageInfo[0]
		if ii.Mime != "image/jpeg" && ii.Mime != "image/png" || ii.ThumbURL == "" {
			continue
		}
		thumb := reThumbWidth.ReplaceAllString(ii.ThumbURL, "/330px-")
		out = append(out, imageCand{URL: ii.ThumbURL, Thumb: thumb,
			Title: strings.TrimPrefix(p.Title, "File:"), W: ii.Width, H: ii.Height})
	}
	return out, nil
}

var reThumbWidth = regexp.MustCompile(`/\d+px-`)

func openverseImages(ctx context.Context, q, kind string, year int) ([]imageCand, error) {
	var res struct {
		Results []struct {
			Title     string `json:"title"`
			URL       string `json:"url"`
			Thumbnail string `json:"thumbnail"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"results"`
	}
	if err := getJSONCtx(ctx, "https://api.openverse.org/v1/images/?page_size=10&q="+url.QueryEscape(q), &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, x := range res.Results {
		out = append(out, imageCand{URL: x.URL, Thumb: x.Thumbnail, Title: x.Title, W: x.Width, H: x.Height})
	}
	return out, nil
}

func searxngImages(ctx context.Context, base, q, kind string, year int) ([]imageCand, error) {
	query := q
	switch kind {
	case "film":
		query += " poster"
	case "series":
		query += " TV series poster"
	case "music":
		query += " album cover"
	}
	if year > 0 {
		query += " " + strconv.Itoa(year)
	}
	u := strings.TrimRight(base, "/") + "/search?format=json&categories=images&q=" + url.QueryEscape(query)
	var res struct {
		Results []struct {
			Title      string `json:"title"`
			ImgSrc     string `json:"img_src"`
			Thumb      string `json:"thumbnail_src"`
			Resolution string `json:"resolution"`
		} `json:"results"`
	}
	if err := getJSONCtx(ctx, u, &res); err != nil {
		return nil, err
	}
	var out []imageCand
	for _, x := range res.Results {
		c := imageCand{URL: x.ImgSrc, Thumb: x.Thumb, Title: x.Title}
		if w, h, ok := strings.Cut(strings.ReplaceAll(x.Resolution, " ", ""), "x"); ok {
			c.W, _ = strconv.Atoi(w)
			c.H, _ = strconv.Atoi(h)
		}
		if strings.HasPrefix(c.Thumb, "//") {
			c.Thumb = "https:" + c.Thumb
		}
		out = append(out, c)
	}
	return out, nil
}
