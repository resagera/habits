package main

// Полная копия агента — всё, чтобы поднять его на чистой машине: вся папка
// данных (с перекодированным, трейлерами, ключом подписи — ничего не
// выкидываем), бинарник и скрипты из ~/bin, настройки, служба systemd,
// постеры и описания рядом с фильмами, конфиг nginx, присмотр за дисками и
// fstab для справки. Сверху — install.sh (вшит в агент) и инструкция.
//
// В отличие от недельной копии разметки (backup.go) эта никуда не уезжает:
// внутри PIN админки и ключ подписи, а весит она сотни мегабайт. Лежит
// tar.gz в <backup_dir>/full, права 0600, хранятся три последние; собирается
// раз в неделю тем же присмотром (maintWorker) и кнопкой в админке.

import (
	"archive/tar"
	"compress/gzip"
	_ "embed"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed install.sh
var installScript []byte

const (
	fullKeep  = 3
	fullEvery = 7 * 24 * time.Hour
	fullMaxSC = 20 << 20 // спутник крупнее — не спутник
)

var (
	fullExeFn = os.Executable // в тестах подменяется
	fullMu    sync.Mutex      // одна сборка за раз: из присмотра и кнопкой
)

const fullReadme = `ПОЛНАЯ КОПИЯ МЕДИААГЕНТА HABITS — %s, машина %s

Здесь всё, чтобы поднять агент заново на чистой машине (или на этой после
переустановки системы):

  install.sh            установщик: раскладывает всё по местам и запускает
  manifest.env          откуда что было взято (пути, пользователь, машина)
  home/bin/             агент habits-media-agent и скрипты (yt-dlp, присмотр за дисками…)
  home/config/          настройки ~/.config/habits-media-agent.conf (PIN админки, папки медиатеки)
  home/systemd/         служба ~/.config/systemd/user/habits-media-agent.service
  cache/                вся папка данных агента %s:
                        «Продолжить», отметки заставок, подборки, избранное, планы,
                        актёры, оформление, статистика, перекодированное, трейлеры…
  sidecars/             постеры (.jpg) и описания (.info.json) рядом с фильмами — по полным путям
  system/               nginx (/etc/nginx/sites-enabled/default), служба присмотра
                        за дисками, /etc/fstab — для справки

Внутри PIN админки и ключ подписи ссылок: копию никому не отдавать.

КАК ВОССТАНОВИТЬ

1. Поставить Ubuntu/Debian, завести пользователя (лучше тем же именем —
   тогда пути в настройках совпадут; другое имя скрипт тоже переварит).
2. Подключить диски медиатеки и прописать их в /etc/fstab, как в
   system/fstab (точки монтирования /mnt/...), примонтировать: sudo mount -a.
3. Скопировать архив на машину и распаковать:
     tar xzf habits-media-full-ДАТА.tar.gz
     cd habits-media-full-ДАТА
4. Запустить от этого пользователя (не через sudo):
     ./install.sh
   Он спросит перед каждым шагом, где нужен sudo (ffmpeg, nginx, запуск без
   входа в систему, присмотр за дисками). ./install.sh --yes — без вопросов.
   Ничего не стирает: что уже лежало на месте, откладывает в «.bak-ДАТА».
5. Проверить: systemctl --user status habits-media-agent, открыть медиатеку
   на приставке. Сменился адрес машины — поправить его в приложении на
   приставке (долгое «Назад» → настройки).

Если диски подключили позже — запустите ./install.sh ещё раз: он вернёт
постеры и описания, которые в прошлый раз было некуда положить, остальное
сделает заново без вреда.

Пульт на телефоне найдёт агент сам: имя комнаты лежит в cache/room.
`

func (s *server) fullBackupDir() string { return filepath.Join(s.backupDir(), "full") }

func (s *server) fullBackupDue(now time.Time) bool {
	last := s.maint.get().LastFull
	return last == 0 || now.Sub(time.Unix(last, 0)) >= fullEvery
}

// runFullBackup — собрать и записать в состояние присмотра.
func (s *server) runFullBackup() (maintState, error) {
	fullMu.Lock()
	defer fullMu.Unlock()
	start := time.Now()
	path, size, err := s.makeFullBackup()
	if err != nil {
		log.Printf("полная копия не собралась: %v", err)
		s.maint.update(func(v *maintState) { v.LastFullError = err.Error() })
		return s.maint.get(), err
	}
	log.Printf("полная копия: %s (%s) за %s", path, human(size), time.Since(start).Round(time.Second))
	s.maint.update(func(v *maintState) {
		v.LastFull, v.LastFullSize, v.LastFullName, v.LastFullError = time.Now().Unix(), size, filepath.Base(path), ""
	})
	return s.maint.get(), nil
}

// shQuote — значение для manifest.env, который install.sh читает как shell.
func shQuote(v string) string { return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'" }

func (s *server) makeFullBackup() (string, int64, error) {
	dir := s.fullBackupDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", 0, err
	}
	stamp := time.Now().Format("20060102-1504")
	top := "habits-media-full-" + stamp
	path := filepath.Join(dir, top+".tar.gz")
	tmp := path + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return "", 0, err
	}
	defer os.Remove(tmp)
	// перекодированное видео не сжимается: быстрый уровень, а не лучший
	gz, _ := gzip.NewWriterLevel(f, gzip.BestSpeed)
	tw := tar.NewWriter(gz)
	if err := s.writeFullBackup(tw, top, s.fullExclude()); err != nil {
		f.Close()
		return "", 0, err
	}
	if err := tw.Close(); err != nil {
		f.Close()
		return "", 0, err
	}
	if err := gz.Close(); err != nil {
		f.Close()
		return "", 0, err
	}
	st, err := f.Stat()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", 0, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", 0, err
	}
	s.dropOldFull(dir)
	return path, st.Size(), nil
}

// fullPaths — откуда берутся агент, скрипты и служба.
func fullPaths() (home, exe, binDir, unit string) {
	home, _ = os.UserHomeDir()
	exe, _ = fullExeFn()
	if exe != "" {
		if r, err := filepath.EvalSymlinks(exe); err == nil {
			exe = r
		}
	}
	binDir = filepath.Join(home, "bin")
	if exe != "" && filepath.Dir(exe) != binDir {
		binDir = filepath.Dir(exe)
	}
	return home, exe, binDir, filepath.Join(home, ".config", "systemd", "user", "habits-media-agent.service")
}

// fullBinFiles — что из папки агента идёт в копию: всё, кроме старых копий
// самого агента (.prev и т.п.).
func fullBinFiles(binDir, exe string) [][2]string {
	var out [][2]string
	if entries, err := os.ReadDir(binDir); err == nil {
		for _, e := range entries {
			n := e.Name()
			if !e.Type().IsRegular() || (strings.HasPrefix(n, "habits-media-agent.") && !strings.HasSuffix(n, ".sh")) {
				continue
			}
			out = append(out, [2]string{filepath.Join(binDir, n), n})
		}
	}
	if exe != "" && filepath.Dir(exe) != binDir {
		out = append(out, [2]string{exe, "habits-media-agent"})
	}
	return out
}

var fullSystemFiles = [][2]string{{"/etc/nginx/sites-enabled/default", "nginx-default"},
	{"/etc/systemd/system/habits-disk-watch.service", "habits-disk-watch.service"}, {"/etc/fstab", "fstab"}}

func (s *server) writeFullBackup(tw *tar.Writer, top string, ex map[string]bool) error {
	home, exe, binDir, unit := fullPaths()
	host, _ := os.Hostname()
	user := os.Getenv("USER")
	conf := configPath()
	now := time.Now()
	addBytes := func(name string, data []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{Name: top + "/" + name, Mode: mode, Size: int64(len(data)),
			ModTime: now, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	skipped := make([]string, 0, len(ex))
	for k := range ex {
		skipped = append(skipped, k)
	}
	sort.Strings(skipped)
	readme := fmt.Sprintf(fullReadme, now.Format("02.01.2006 15:04"), host, s.cfg.cache)
	if len(skipped) > 0 {
		var b strings.Builder
		b.WriteString("\nВ ЭТОЙ КОПИИ НЕТ (убрано в админке): ")
		for i, k := range skipped {
			if i > 0 {
				b.WriteString("; ")
			}
			b.WriteString(fullPartTitle(k))
		}
		b.WriteString(".\nПри восстановлении это останется как есть на машине (или соберётся заново).\n")
		readme += b.String()
	}
	if err := addBytes("ВОССТАНОВЛЕНИЕ.txt", []byte(readme), 0o644); err != nil {
		return err
	}
	if err := addBytes("install.sh", installScript, 0o755); err != nil {
		return err
	}
	var m strings.Builder
	for _, kv := range [][2]string{{"CREATED", now.Format("02.01.2006 15:04")}, {"HOST", host}, {"ORIG_USER", user},
		{"ORIG_HOME", home}, {"CACHE", s.cfg.cache}, {"CONF", conf}, {"BIN_DIR", binDir}} {
		fmt.Fprintf(&m, "%s=%s\n", kv[0], shQuote(kv[1]))
	}
	for i, l := range s.cfg.roots {
		fmt.Fprintf(&m, "ROOT_%d=%s\n", i+1, shQuote(l.Path+" | "+l.Title+" | "+l.Kind))
	}
	fmt.Fprintf(&m, "SKIPPED=%s\n", shQuote(strings.Join(skipped, " ")))
	if err := addBytes("manifest.env", []byte(m.String()), 0o644); err != nil {
		return err
	}

	if !ex["bin"] {
		for _, f := range fullBinFiles(binDir, exe) {
			if err := addFile(tw, f[0], top+"/home/bin/"+f[1]); err != nil {
				return err
			}
		}
	}
	if !ex["config"] {
		if conf != "" && exists(conf) {
			if err := addFile(tw, conf, top+"/home/config/habits-media-agent.conf"); err != nil {
				return err
			}
		}
		if exists(unit) {
			if err := addFile(tw, unit, top+"/home/systemd/habits-media-agent.service"); err != nil {
				return err
			}
		}
	}

	// вся папка данных; копии — не внутрь копии, недописанное — мимо
	skip := []string{filepath.Clean(s.backupDir())}
	err := filepath.WalkDir(s.cfg.cache, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // пропала посреди обхода — не беда
		}
		for _, sk := range skip {
			if p == sk || strings.HasPrefix(p, sk+string(filepath.Separator)) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		rel, _ := filepath.Rel(s.cfg.cache, p)
		if k := fullCacheKey(rel, d.IsDir()); ex[k] || k == fullOldBackups {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasSuffix(p, ".part") || strings.HasSuffix(p, ".tmp") {
			return nil
		}
		return addFile(tw, p, top+"/cache/"+filepath.ToSlash(rel))
	})
	if err != nil {
		return err
	}

	for _, sc := range s.fullSidecars() {
		if ex["sidecars"] {
			break
		}
		if err := addFile(tw, sc, top+"/sidecars/"+strings.TrimPrefix(filepath.ToSlash(sc), "/")); err != nil {
			return err
		}
	}

	// системное — что читается без root
	for _, x := range fullSystemFiles {
		if !ex["system"] && exists(x[0]) {
			if err := addFile(tw, x[0], top+"/system/"+x[1]); err != nil && !os.IsPermission(err) {
				return err
			}
		}
	}
	return nil
}

// fullSidecars — постеры, описания и обложки, которые агент кладёт рядом с
// файлами медиатеки. У фото и музыки соседний снимок — это сам снимок, а не
// постер, поэтому там берём только описания и обложки папок.
func (s *server) fullSidecars() []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if seen[p] {
			return
		}
		seen[p] = true
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() <= fullMaxSC {
			out = append(out, p)
		}
	}
	for _, lib := range s.cfg.roots {
		if !lib.available() {
			continue
		}
		withPosters := lib.Kind != "photo" && lib.Kind != "music"
		_ = filepath.WalkDir(lib.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				add(filepath.Join(p, coverFile))
				if p == lib.Path {
					return nil
				}
			} else if strings.HasSuffix(p, infoSuffix) || !withPosters {
				return nil
			}
			base := posterBase(p, d.IsDir())
			add(base + infoSuffix)
			if withPosters || d.IsDir() {
				for _, ext := range posterExts {
					if base+ext != p {
						add(base + ext)
					}
				}
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

// addFile — файл в архив. Если он меняется прямо сейчас и стал короче, хвост
// добиваем нулями: архив должен остаться целым.
func addFile(tw *tar.Writer, src, name string) error {
	f, err := os.Open(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	h, err := tar.FileInfoHeader(st, "")
	if err != nil {
		return err
	}
	h.Name, h.Uname, h.Gname = name, "", ""
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	n, err := io.CopyN(tw, f, st.Size())
	if err != nil && err != io.EOF {
		return err
	}
	if n < st.Size() {
		_, err = io.CopyN(tw, zeroReader{}, st.Size()-n)
	}
	return err
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func (s *server) dropOldFull(dir string) {
	names, _ := filepath.Glob(filepath.Join(dir, "habits-media-full-*.tar.gz"))
	sort.Strings(names) // имя со временем — порядок и есть хронология
	for i := 0; i < len(names)-fullKeep; i++ {
		_ = os.Remove(names[i])
	}
}

// POST /api/admin/backup/full — собрать полную копию сейчас. Она собирается
// минуту-другую, поэтому ответ сразу, а итог видно в «Сервисе».
func (s *server) adminFullBackup(w http.ResponseWriter, r *http.Request) {
	if !fullMu.TryLock() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "полная копия уже собирается"})
		return
	}
	fullMu.Unlock()
	go func() { _, _ = s.runFullBackup() }()
	writeJSON(w, http.StatusAccepted, map[string]any{"started": true, "dir": s.fullBackupDir()})
}
