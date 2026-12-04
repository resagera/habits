#!/usr/bin/env bash
# Сборка APK «Habits TV» для приставки и выкладка на машину с медиаагентом.
#
#   ./build.sh            — собрать dist/habits-tv.apk и dist/habits-tv.json
#   ./build.sh --deploy   — собрать и выложить: медиаагент раздаёт APK по
#                           /tv/app/habits-tv.apk, ссылка — значок Android в
#                           шапке медиатеки
#
# Рядом с APK кладётся habits-tv.json (versionCode, versionName, размер,
# sha256) — по нему установленное приложение узнаёт, что выложена сборка новее,
# и предлагает обновиться. Значения читаются из готового APK (aapt2 badging), а
# не из build.gradle: файл должен описывать именно то, что раздаётся.
#
# Ключ подписи создаётся при первой сборке в ~/.config/habits-tv/ и в
# репозиторий не попадает. Его нельзя терять: обновление, подписанное другим
# ключом, Android поверх старой версии не поставит.
set -euo pipefail
cd "$(dirname "$0")"

KEYDIR="$HOME/.config/habits-tv"
PROPS="$KEYDIR/keystore.properties"
if [ ! -f "$PROPS" ]; then
  mkdir -p "$KEYDIR"
  chmod 700 "$KEYDIR"
  PASS=$(openssl rand -hex 16)
  keytool -genkeypair -keystore "$KEYDIR/release.jks" -alias habits-tv -keyalg RSA \
    -keysize 2048 -validity 10000 -storepass "$PASS" -keypass "$PASS" \
    -dname "CN=Habits TV, O=resager" >/dev/null 2>&1
  printf 'storeFile=%s\nstorePassword=%s\nkeyAlias=habits-tv\nkeyPassword=%s\n' \
    "$KEYDIR/release.jks" "$PASS" "$PASS" > "$PROPS"
  chmod 600 "$PROPS" "$KEYDIR/release.jks"
  echo "==> создан ключ подписи $KEYDIR/release.jks — сохраните его"
fi

export ANDROID_HOME="${ANDROID_HOME:-$HOME/Android/Sdk}"
./gradlew --no-daemon -q assembleRelease
mkdir -p dist
cp app/build/outputs/apk/release/app-release.apk dist/habits-tv.apk
echo "==> dist/habits-tv.apk ($(stat -c %s dist/habits-tv.apk) байт)"

# самый свежий aapt2 из установленных build-tools
AAPT2=$(ls -d "$ANDROID_HOME"/build-tools/*/aapt2 2>/dev/null | sort -V | tail -1)
[ -x "$AAPT2" ] || { echo "нет aapt2 в $ANDROID_HOME/build-tools"; exit 1; }
BADGING=$("$AAPT2" dump badging dist/habits-tv.apk)
VCODE=$(sed -n "s/.*versionCode='\([0-9]*\)'.*/\1/p" <<<"$BADGING" | head -1)
VNAME=$(sed -n "s/.*versionName='\([^']*\)'.*/\1/p" <<<"$BADGING" | head -1)
[ -n "$VCODE" ] && [ -n "$VNAME" ] || { echo "не вышло прочитать версию из APK"; exit 1; }
SIZE=$(stat -c %s dist/habits-tv.apk)
SHA=$(sha256sum dist/habits-tv.apk | cut -d' ' -f1)
printf '{"versionCode":%s,"versionName":"%s","size":%s,"sha256":"%s","builtAt":"%s"}\n' \
  "$VCODE" "$VNAME" "$SIZE" "$SHA" "$(date -Is)" > dist/habits-tv.json
echo "==> dist/habits-tv.json (версия $VNAME, код $VCODE)"

if [ "${1:-}" = "--deploy" ]; then
  python3 - <<'PY'
import importlib.util, os, shlex
here = os.path.abspath('.')
spec = importlib.util.spec_from_file_location(
    'rr', os.path.join(here, '..', 'media-agent', 'recode-remote.py'))
rr = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rr)
remote = rr.Remote(*rr.load_access())
app_dir = '/home/res/.cache/habits-media/app'
remote.run('mkdir -p ' + shlex.quote(app_dir))
# APK кладётся первым, файл с версией — последним: иначе приложение успеет
# увидеть новую версию и начнёт качать ещё старый APK
for name in ('habits-tv.apk', 'habits-tv.json'):
    local, dst = os.path.join('dist', name), app_dir + '/' + name
    if remote.push(local, dst + '.part') != 0 or \
            remote.size(dst + '.part') != os.path.getsize(local):
        raise SystemExit('не выложилось: ' + name)
    remote.run(f'mv -f {shlex.quote(dst)}.part {shlex.quote(dst)}')
remote.close()
print('==> выложено: http://192.168.0.79/tv/app/habits-tv.apk (+ habits-tv.json)')
PY
fi
