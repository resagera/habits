#!/usr/bin/env bash
# Восстановление habits-media-agent из полной копии (habits-media-full-ДАТА.tar.gz).
#
#   tar xzf habits-media-full-ДАТА.tar.gz
#   cd habits-media-full-ДАТА
#   ./install.sh          # перед каждым шагом с sudo спрашивает
#   ./install.sh --yes    # без вопросов
#
# Запускать от пользователя, под которым будет работать агент (НЕ root):
# sudo скрипт попросит сам, только для системных шагов (программы, nginx,
# запуск без входа в систему, присмотр за дисками).
#
# Ничего не стирает: что уже лежит на месте (бинарник, настройки, кэш), уходит
# рядом в «.bak-ДАТА». Скрипт вшит в агент и кладётся в каждую полную копию.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
YES=0
[ "${1:-}" = "--yes" ] && YES=1
if [ "$(id -u)" -eq 0 ]; then
  echo "Запустите от обычного пользователя: sudo скрипт спросит сам."
  exit 1
fi
[ -f "$HERE/manifest.env" ] || { echo "Нет manifest.env — это не папка полной копии."; exit 1; }
# ORIG_HOME, ORIG_USER, HOST, CREATED, CACHE, CONF, BIN_DIR, SKIPPED
SKIPPED=""
. "$HERE/manifest.env"

STAMP=$(date +%Y%m%d-%H%M%S)
say() { printf '\n== %s\n' "$*"; }
ask() {
  [ "$YES" = 1 ] && return 0
  local a
  read -r -p "$1 [y/N] " a
  [[ "$a" =~ ^[yYдД] ]]
}
# пути копии — под домом старого пользователя; на новой машине дом может быть другим
map() {
  local p="$1"
  case "$p" in
    "$ORIG_HOME"/*) printf '%s\n' "$HOME${p#"$ORIG_HOME"}" ;;
    *) printf '%s\n' "$p" ;;
  esac
}

say "Копия от $CREATED, машина $HOST, пользователь $ORIG_USER"
if [ -n "$SKIPPED" ]; then
  echo "В копию не входило (убрано в админке): $SKIPPED — это останется как есть на машине."
fi

say "1. Программы"
missing=()
for c in ffmpeg ffprobe pdftoppm pdfinfo python3; do
  command -v "$c" >/dev/null 2>&1 || missing+=("$c")
done
if [ ${#missing[@]} -gt 0 ]; then
  pkgs=()
  for c in "${missing[@]}"; do
    case "$c" in
      ffmpeg | ffprobe) pkgs+=(ffmpeg) ;;
      pdftoppm | pdfinfo) pkgs+=(poppler-utils) ;;
      python3) pkgs+=(python3) ;;
    esac
  done
  mapfile -t pkgs < <(printf '%s\n' "${pkgs[@]}" | sort -u)
  echo "Не хватает: ${missing[*]} (без ffmpeg агент не сможет разбирать и перекодировать видео)"
  if ask "Поставить: sudo apt-get install ${pkgs[*]}?"; then
    sudo apt-get install -y "${pkgs[@]}"
  fi
else
  echo "ffmpeg, ffprobe, pdftoppm, pdfinfo, python3 — на месте"
fi

systemctl --user stop habits-media-agent 2>/dev/null || true

say "2. Агент и скрипты"
BIN=$(map "$BIN_DIR")
mkdir -p "$BIN"
for f in "$HERE"/home/bin/*; do
  [ -e "$f" ] || continue
  t="$BIN/$(basename "$f")"
  if [ -e "$t" ]; then cp -a "$t" "$t.bak-$STAMP"; fi
  cp -a "$f" "$t"
done
echo "→ $BIN"

say "3. Настройки"
C=$(map "$CONF")
if [ -f "$HERE/home/config/habits-media-agent.conf" ]; then
  mkdir -p "$(dirname "$C")"
  if [ -e "$C" ]; then cp -a "$C" "$C.bak-$STAMP"; fi
  cp -a "$HERE/home/config/habits-media-agent.conf" "$C"
  chmod 600 "$C"
  if [ "$HOME" != "$ORIG_HOME" ]; then
    sed -i "s|$ORIG_HOME/|$HOME/|g" "$C"
  fi
  echo "→ $C (PIN админки и папки медиатеки — как были)"
else
  echo "настроек в копии нет — оставляю $C как есть"
fi

say "4. Служба"
U="$HOME/.config/systemd/user/habits-media-agent.service"
if [ -f "$HERE/home/systemd/habits-media-agent.service" ]; then
  mkdir -p "$(dirname "$U")"
  cp "$HERE/home/systemd/habits-media-agent.service" "$U"
  systemctl --user daemon-reload
  echo "→ $U"
else
  echo "службы в копии нет — оставляю как есть"
fi

say "5. Данные агента"
# по частям: что есть в копии, заменяется (прежнее — в .bak-ДАТА), чего в
# копии нет (убрано в админке), остаётся на месте
K=$(map "$CACHE")
mkdir -p "$K"
moved=0
if [ -d "$HERE/cache" ]; then
  while IFS= read -r -d '' e; do
    n=$(basename "$e")
    if [ -e "$K/$n" ]; then
      mkdir -p "$K.bak-$STAMP"
      mv "$K/$n" "$K.bak-$STAMP/"
      moved=$((moved + 1))
    fi
    cp -a "$e" "$K/"
  done < <(find "$HERE/cache" -mindepth 1 -maxdepth 1 -print0)
fi
[ "$moved" -gt 0 ] && echo "прежнее отложено: $K.bak-$STAMP"
echo "→ $K ($(du -sh "$K" | cut -f1))"

say "6. Постеры и описания рядом с фильмами"
restored=0
already=0
nodir=0
if [ -d "$HERE/sidecars" ]; then
  while IFS= read -r -d '' f; do
    dst=$(map "${f#"$HERE/sidecars"}")
    if [ ! -d "$(dirname "$dst")" ]; then
      nodir=$((nodir + 1))
      continue
    fi
    if [ -e "$dst" ]; then
      already=$((already + 1))
      continue
    fi
    cp -a "$f" "$dst" && restored=$((restored + 1))
  done < <(find "$HERE/sidecars" -type f -print0)
fi
echo "вернул $restored, уже были на месте $already, нет папки (диск не подключён?) $nodir"
if [ "$nodir" -gt 0 ]; then
  echo "Подключите диски и запустите ./install.sh ещё раз — уже сделанное он не испортит."
fi

say "7. Система (sudo)"
if ! loginctl show-user "$USER" 2>/dev/null | grep -q 'Linger=yes'; then
  echo "Без этого агент стартует только после входа в систему."
  if ask "Запускать агент без входа: sudo loginctl enable-linger $USER?"; then
    sudo loginctl enable-linger "$USER"
  fi
fi
if [ -f "$HERE/system/nginx-default" ] && ! grep -qs 'location /tv/' /etc/nginx/sites-enabled/default; then
  echo "В nginx нет блока /tv/ — без него приставка не откроет медиатеку на 80-м порту."
  if ask "Поставить nginx и положить сохранённый конфиг (старый — в .bak)?"; then
    command -v nginx >/dev/null 2>&1 || sudo apt-get install -y nginx
    if [ -e /etc/nginx/sites-enabled/default ]; then
      sudo cp -a /etc/nginx/sites-enabled/default "/etc/nginx/sites-enabled/default.bak-$STAMP"
    fi
    sudo cp "$HERE/system/nginx-default" /etc/nginx/sites-enabled/default
    sudo nginx -t && sudo systemctl reload nginx
  fi
fi
if [ -f "$HERE/system/habits-disk-watch.service" ] && [ ! -e /etc/systemd/system/habits-disk-watch.service ] &&
  [ -x "$BIN/disk-watch-install.sh" ]; then
  if ask "Поставить присмотр за дисками (sudo $BIN/disk-watch-install.sh)?"; then
    sudo "$BIN/disk-watch-install.sh"
  fi
fi
if [ -f "$HERE/system/fstab" ]; then
  echo "Диски медиатеки в старом /etc/fstab — проверьте, что они есть и в нынешнем:"
  grep -E '/mnt/' "$HERE/system/fstab" || echo "(строк с /mnt/ нет)"
fi

say "8. Запуск"
systemctl --user enable --now habits-media-agent
sleep 3
systemctl --user is-active habits-media-agent || true
journalctl --user -u habits-media-agent -n 6 --no-pager -o cat || true
say "Готово. Откройте медиатеку на приставке; если адрес машины сменился — поправьте его в приложении (долгое «Назад» → настройки)."
