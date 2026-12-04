#!/usr/bin/env python3
"""
Отправка сериала или фильма с этой машины на медиасервер — одной командой.

Скрипт сам решает, что делать с каждым файлом:
  - видео h264/hevc/av1/vp9 копируется как есть (скорость диска), иначе
    перекодируется в h264; `--h264` перекодирует даже копируемое — hevc играет
    на приставке, но не в браузере компьютера;
  - звук AAC/MP3 в стерео копируется, остальное (AC3, DTS, 5.1) — в AAC стерео;
  - контейнер всегда MP4 с faststart; субтитры и обложки отбрасываются.
Дорожек можно взять несколько (`--audio 0,11`), но приставка играет первую из
них. `--scale`, `--crf` и `--bitrate` уменьшают картинку, качество или прямо
битрейт — тогда видео идёт заново, даже если его можно было скопировать.
`--crf` держит качество и отпускает размер, `--bitrate` — наоборот. `--tune
animation` — для аниме и мультфильмов. Уже лежащее на той стороне пропускается,
`--replace` перезаписывает (нужно, когда файл переделывают — например, из hevc
в h264).
`--out ПАПКА` — только собрать MP4 туда (той же раскладкой, что на приставке) и
оставить: без отправки, без удаления, без связи с приставкой.
Сначала печатает план — сколько файлов, что копируется, что перекодируется,
куда ляжет, — потом работает конвейером: пока файл уезжает по сети, следующий
уже собирается.

Папка сериала сохраняет структуру сезонов: Fauda/S01/E01.avi уедет в
<библиотека>/Fauda/S01/E01.mp4 — по разбиению на сезоны медиатека и узнаёт
сериал. Отдельный файл считается фильмом и ложится в библиотеку фильмов.
Сериалы едут на новый диск приставки, но если сериал с таким именем уже лежит
на старом, новый сезон доезжает туда же — к своим.

Папка с НАБОРОМ ФИЛЬМОВ («Гарри Поттер Коллекция») — это `--films`: каждый
файл уедет в библиотеку фильмов отдельной плиткой, а имя соберётся из имени
файла («1 Гарри Поттер и филосовский камень 2001г.mkv» → «Гарри Поттер и
филосовский камень (2001)»). Без этого ключа папка считается сериалом, и
восемь фильмов стали бы восемью «сериями» одного «сериала».

Уже лежащие на той стороне файлы пропускаются: прерванный прогон просто
запускают заново. Оригиналы не трогаются. Пропала сеть — отдача ждёт её до
30 минут и повторяет тот же файл, а не валит все оставшиеся.

    ./send-series.py "/путь/Legion (2017)" --audio 0 --dry-run   # только план
    ./send-series.py "/путь/Legion (2017)" --audio 0             # поехали
    ./send-series.py "/путь/Film.2020.1080p.mkv" --audio 1 --name "Фильм (2020)"  # фильм
    ./send-series.py /путь/Сериал --only "Season 02"             # один сезон
    ./send-series.py "/путь/Гарри Поттер Коллекция" --films      # папка фильмов
    ./send-series.py "/путь/Film.mkv" --audio 0,11               # две дорожки: дубляж и оригинал
    ./send-series.py "/путь/Legion (2017)" --out /mnt/usb        # только собрать в папку, без отправки
    ./send-series.py "/путь/Film.mkv" --audio 0 --scale 720p     # уменьшить картинку
    ./send-series.py "/путь/Film.mkv" --audio 0 --bitrate 4M     # задать битрейт
    ./send-series.py "/путь/Запись.mkv" --clips --folder "Игра"  # в «Видеоролики», папкой «Игра»
    ./send-series.py "/путь/Запись.mkv" --clips --split 60       # порезать на части по часу

`--clips` кладёт в «Видеоролики» (папкой: `--folder` или имя файла/папки).
`--split N` режет каждый файл на части по N минут без перекодирования:
«Часть 01 (0:00–1:00)», «Часть 02 (1:00–2:00)»… Разрез приходится на ближайший
ключевой кадр, поэтому соседние части могут повторять пару секунд. Длинные
записи иначе почти не открываются: оглавление MP4 растёт с длиной, у 28 часов
это ~170 МБ, и приставка разбирает его минутами.
"""
import argparse
import importlib.util
import json
import os
import queue
import re
import shlex
import subprocess
import sys
import threading
import time
from collections import Counter

HERE = os.path.dirname(os.path.abspath(__file__))
# Сериалы кладём на НОВЫЙ диск (8 ТБ, подключён 17.10.2026), а на старом
# (477 ГБ) лежит всё, что уехало раньше. Старые корни — не свалка, а список
# мест, где надо посмотреть, не живёт ли этот сериал уже там: новый сезон
# должен доехать к своим, иначе сезоны расползутся по дискам и в каталоге
# появятся две плитки с одним названием.
SERIES_ROOT = '/mnt/mybook/rudb/media/serials'
SERIES_ROOTS_OLD = ('/mnt/media/rudb/media/serials',)
# Фильмы переезжают с системного диска приставки (там кончалось место) на тот
# же новый. Пока переезд не прошёл, корня на новом диске нет — тогда фильм
# едет в старый: скрипт не надо править ни до переезда, ни после.
FILMS_ROOT = '/mnt/mybook/rudb/media/films'
FILMS_ROOTS_OLD = ('/home/res/rudb/media/films',)
# Аниме — своя библиотека и свой раздел в медиатеке: смешивать его с сериалами
# не хочется, а в остальном это такой же сериал с сезонами.
ANIME_ROOT = '/mnt/mybook/rudb/media/anime'
# Видеоролики (записи игр, лекции, выпуски шоу) — библиотека вида «clips»:
# постеры в интернете не ищутся, папка — плитка, ролики в ней идут подряд.
CLIPS_ROOT = '/mnt/mybook/rudb/media/video'
# Где собирать временные MP4. Это список, а не одна папка: прежнее значение по
# умолчанию лежало на съёмном томе, который то смонтирован, то нет, и скрипт
# падал PermissionError ещё до работы — приходилось каждый раз писать --workdir
# руками. Порядок — по предпочтению: сначала внутренние NVMe (исходник обычно на
# внешнем USB, и чтение с записью не спорят за одну шину), потом внешние диски.
WORKDIRS = (
    '/home/resager/rudb/mount/2tb-ext-part/rudb/temp',
    '/home/resager/rudb/temp',
    '/media/resager/4tbWdPortable/rudb/temp',
    '/media/resager/a25e7fed-287a-455d-a4af-40dd1fc70868/home/sah/rudb',
)
WORKDIR_FREE = 8 << 30  # две 1080p-серии разом плюс запас: диски дома забиты под ноль
VIDEO_EXT = ('.avi', '.mkv', '.mp4', '.m4v', '.mov', '.ts', '.wmv', '.flv', '.mpg', '.mpeg', '.webm')
COPY_VIDEO = {'h264', 'hevc', 'av1', 'vp9'}
COPY_AUDIO = {'aac', 'mp3'}  # браузер приставки играет их как есть
DONE = object()


def load(name, file):
    spec = importlib.util.spec_from_file_location(name, os.path.join(HERE, file))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


# Имя фильма из имени файла: «1 Гарри Поттер и филосовский камень 2001г.mkv» →
# «Гарри Поттер и филосовский камень (2001)». Номер в начале — это порядок в
# коллекции, а не часть названия; год из середины переезжает в скобки, по нему
# медиатека ищет постер и описание.
FILM_TAGS = re.compile(r'(?i)(?:^|[\s.(_\-\[])(?:x26[45]|h\.?26[45]|hevc|avc|bd-?rip|br-?rip|web-?dl|web-?rip|'
                       r'hdtv|hd-?rip|dvd-?rip|remux|\d{3,4}p|4k|uhd|dual|lic|rus|eng)(?:$|[\s.)_\-\]]).*$')


def film_name(path):
    name = os.path.splitext(os.path.basename(path))[0]
    name = re.sub(r'^\s*\d{1,2}\s*[.)\-_]?\s+', '', name)          # номер в коллекции
    if ' ' not in name:
        name = name.replace('.', ' ').replace('_', ' ')            # «The.Gentlemen.2019»
    m = re.search(r'(?:19|20)\d{2}', name)
    year = m.group(0) if m else ''
    if year:
        name = re.sub(r'[\s._(\[-]*' + year + r'\s*(?:г\.?|год)?[\s._)\]-]*', ' ', name)
    name = re.sub(r'\[[^\]]*\]', ' ', name)                        # «[rutor.is]»
    name = FILM_TAGS.sub('', name)                                 # хвост раздачи
    # хвост мог отрезаться внутри скобки: «Samy.Luchshy.Film.(promo.rus)» →
    # «Samy Luchshy Film (promo». Незакрытую скобку и всё после неё убираем,
    # закрытую («Movie (Director's Cut)») не трогаем
    name = re.sub(r'\s*[(\[{][^)\]}]*$', '', name)
    name = re.sub(r'\s+', ' ', name).strip(' .-_')
    return f'{name} ({year})' if year else name


def natural_key(s):
    """«S2» раньше «S10», «E9» раньше «E10»."""
    return [int(t) if t.isdigit() else t.lower() for t in re.split(r'(\d+)', s)]


def series_dest(remote, name, dest_root=''):
    """Папка сериала на той стороне. Явный --dest-root главнее всего, иначе
    новый сериал едет на новый диск, а уже лежащий на старом — к себе."""
    if dest_root:
        return dest_root.rstrip('/') + '/' + name
    for root in SERIES_ROOTS_OLD:
        here = root.rstrip('/') + '/' + name
        if remote.run('test -d ' + shlex.quote(here))[0] == 0:
            return here
    return SERIES_ROOT.rstrip('/') + '/' + name


def anime_dest(remote, name, dest_root=''):
    """Папка аниме на той стороне. Отдельный корень, потому что в конфиге
    агента это отдельная библиотека вида «anime»."""
    if dest_root:
        return dest_root.rstrip('/') + '/' + name
    return ANIME_ROOT.rstrip('/') + '/' + name


def clips_dest(folder, dest_root=''):
    """Папка роликов на той стороне: библиотека «Видеоролики» и в ней папка."""
    return (dest_root or CLIPS_ROOT).rstrip('/') + '/' + folder


def clock(sec):
    """0∶00, 1∶30 — время начала и конца части в её имени. Не двоеточие, а
    «∶» (U+2236): большой диск приставки — exFAT, двоеточие там запрещено."""
    sec = int(round(sec))
    return f'{sec // 3600}∶{sec % 3600 // 60:02d}'


# exFAT/NTFS не берут в именах « " * / : < > ? \ | » — файл не создаётся, и
# отдача падает невнятным «Socket is closed». Меняем на похожие и разрешённые.
FS_SAFE = str.maketrans({':': '∶', '?': '？', '*': '＊', '"': "''", '<': '‹', '>': '›', '|': '¦', '\\': '⧵'})


def safe_name(name):
    return name.translate(FS_SAFE).rstrip(' .')


def split_parts(duration, minutes):
    """[(начало, длина), …] частей по minutes минут. Хвост короче пяти минут
    приклеивается к последней части: отдельный огрызок никому не нужен."""
    step = minutes * 60.0
    parts, start = [], 0.0
    while start < duration - 0.5:
        length = min(step, duration - start)
        if duration - (start + length) < 300:
            length = duration - start
        parts.append((start, length))
        start += length
    return parts


def films_dest(remote, dest_root=''):
    """Корень библиотеки фильмов на той стороне: новый, если он уже есть,
    иначе старый. Так отправка попадает туда, откуда медиатека и показывает."""
    if dest_root:
        return dest_root.rstrip('/')
    for root in (FILMS_ROOT,) + FILMS_ROOTS_OLD:
        if remote.run('test -d ' + shlex.quote(root.rstrip('/')))[0] == 0:
            return root.rstrip('/')
    return FILMS_ROOT.rstrip('/')


def collect(root, only):
    files = []
    for dirpath, dirnames, filenames in os.walk(root):
        dirnames.sort(key=natural_key)
        for name in filenames:
            if name.lower().endswith(VIDEO_EXT) and not name.startswith('.'):
                full = os.path.join(dirpath, name)
                if only and only.lower() not in os.path.relpath(full, root).lower():
                    continue
                files.append(full)
    files.sort(key=lambda p: natural_key(os.path.relpath(p, root)))
    return files


def probe(path):
    out = subprocess.run(['ffprobe', '-v', 'error', '-print_format', 'json', '-show_format',
                          '-show_streams', path], capture_output=True, text=True).stdout
    try:
        data = json.loads(out)
    except ValueError:
        return None
    video = next((s for s in data.get('streams', []) if s.get('codec_type') == 'video'
                  and s.get('disposition', {}).get('attached_pic') != 1), None)
    audio = [s for s in data.get('streams', []) if s.get('codec_type') == 'audio']
    return {
        'audio_tags': [{k.lower(): v for k, v in (a.get('tags') or {}).items()} for a in audio],
        'vcodec': (video or {}).get('codec_name', ''),
        'height': (video or {}).get('height', 0),
        'width': (video or {}).get('width', 0),
        'audio': [(a.get('codec_name', ''), a.get('channels', 0)) for a in audio],
        'duration': float(data.get('format', {}).get('duration') or 0),
        'size': int(data.get('format', {}).get('size') or os.path.getsize(path)),
    }


def parse_audio(value):
    """--audio: «0», «0,11» (несколько дорожек) или «all»/«-1» (все). None — все."""
    value = (value or '').strip().lower()
    if value in ('', 'all', '-1'):
        return None
    try:
        idx = [int(x) for x in re.split(r'[,\s]+', value) if x != '']
    except ValueError:
        sys.exit(f'--audio: нужен номер дорожки, список через запятую или all, а не «{value}»')
    if any(i < 0 for i in idx):
        sys.exit('--audio: номера дорожек начинаются с нуля')
    return idx


def parse_scale(value):
    """--scale: «720p», «1280x720» или «70%». Фильтр ffmpeg, подпись и во сколько
    раз меньше станет картинка (для оценки времени и размера)."""
    value = (value or '').strip().lower().replace(' ', '')
    if not value:
        return None, '', 1.0
    m = re.fullmatch(r'(\d{2,3})%', value)
    if m:
        k = int(m.group(1)) / 100
        if not 0.1 <= k <= 1:
            sys.exit('--scale: проценты от 10 до 100 — увеличивать картинку незачем')
        # чётные стороны обязательны для h264
        return f'scale=w=trunc(iw*{k}/2)*2:h=trunc(ih*{k}/2)*2', f'{m.group(1)}%', k * k
    m = re.fullmatch(r'(\d{3,4})x(\d{3,4})', value)
    if m:
        w, h = m.groups()
        # min(): маленькое видео не растягиваем, только большое ужимаем
        return (f"scale=w='min({w},iw)':h='min({h},ih)':force_original_aspect_ratio=decrease:force_divisible_by=2",
                f'{w}×{h}', min(1.0, int(w) * int(h) / (1920 * 1080)))
    m = re.fullmatch(r'(\d{3,4})p?', value)
    if m:
        h = m.group(1)
        return f"scale=w=-2:h='min({h},ih)'", f'{h}p', min(1.0, (int(h) / 1080) ** 2)
    sys.exit(f'--scale: «720p», «1280x720» или «70%», а не «{value}»')


def parse_bitrate(value):
    """--bitrate: «4M», «2500k», «4000000». Возвращает бит/с."""
    value = (value or '').strip().lower().replace(' ', '')
    if not value:
        return 0
    m = re.fullmatch(r'(\d+(?:[.,]\d+)?)([mkк]?)', value)
    if not m:
        sys.exit(f'--bitrate: «4M» или «2500k», а не «{value}»')
    n = float(m.group(1).replace(',', '.'))
    n *= {'m': 1e6, 'k': 1e3, 'к': 1e3, '': 1}[m.group(2)]
    if not 200e3 <= n <= 50e6:
        sys.exit('--bitrate: от 200k до 50M — за этими краями либо каша, либо бессмысленно')
    return int(n)


def plan_file(info, audio, rescale, force_h264=False):
    """Что делать с файлом: копировать ли видео и звук. None — файл не годится."""
    if not info or not info['vcodec']:
        return None
    if audio is not None and any(i >= len(info['audio']) for i in audio):
        return None
    tracks = info['audio'] if audio is None else [info['audio'][i] for i in audio]
    return {
        # менять разрешение или качество, не трогая видео, нельзя — только заново
        # force_h264 — «привести к h264», а не «жать всё заново»: готовый h264
        # копируем как раньше, иначе сторож папки гонял бы через x264 каждый
        # фильм, теряя качество и часы на то, что и так играет везде
        'vcopy': (info['vcodec'] in COPY_VIDEO and not rescale
                  and not (force_h264 and info['vcodec'] != 'h264')),
        'vcodec': info['vcodec'],
        # копируем звук, только если ВСЕ берущиеся дорожки играют как есть
        'acopy': bool(tracks) and all(c in COPY_AUDIO and 0 < ch <= 2 for c, ch in tracks),
        'tracks': tracks,
        'audio_tags': info.get('audio_tags') or [],
    }


def ffmpeg_args(src, dst, plan, audio, vfilter, crf, bitrate=0, preset='veryfast', tune=''):
    args = ['ffmpeg', '-v', 'error', '-y']
    if plan.get('cut'):
        # часть длинной записи: поиск до -i — быстрый, по ключевым кадрам
        args += ['-ss', f'{plan["cut"][0]:.3f}']
    args += ['-i', src]
    if plan.get('cut'):
        args += ['-t', f'{plan["cut"][1]:.3f}', '-avoid_negative_ts', 'make_zero']
    args += ['-map', '0:v:0']
    if plan['tracks']:
        args += sum(([['-map', f'0:a:{i}'] for i in audio] if audio is not None
                     else [['-map', '0:a']]), [])
    if plan['vcopy']:
        args += ['-c:v', 'copy']
        if plan.get('vcodec') == 'hevc':
            # HEVC в MP4 подписывается двояко: hev1 или hvc1. ffmpeg ставит
            # hev1, а браузеры играют только hvc1 — поток тот же, меняется
            # четырёхбуквенный код дорожки. Приставке всё равно, остальным нет.
            args += ['-tag:v', 'hvc1']
    else:
        args += ['-c:v', 'libx264', '-preset', preset, '-pix_fmt', 'yuv420p']
        if tune:
            # «animation» заметно помогает аниме: рисованная картинка — большие
            # ровные заливки, и x264 по умолчанию режет их блоками и полосами
            args += ['-tune', tune]
        if bitrate:
            # заданный битрейт: один проход с потолком, чтобы сложные сцены не
            # разносили файл вдвое (буфер в две секунды — как у веб-раздач)
            args += ['-b:v', str(bitrate), '-maxrate', str(int(bitrate * 1.5)),
                     '-bufsize', str(int(bitrate * 3))]
        else:
            args += ['-crf', str(crf)]
        if vfilter:
            args += ['-vf', vfilter]
    if plan['tracks']:
        # 5.1 в браузере приставки девать некуда — стерео
        args += ['-c:a', 'copy'] if plan['acopy'] else ['-c:a', 'aac', '-b:a', '160k', '-ac', '2']
        # Плеер включает дорожку, помеченную default, а не первую по порядку:
        # в исходнике таким помечен дубляж, и без этих строк взятые «0,11»
        # легли бы в нужном порядке, а зазвучала бы не та, что просили.
        for n in range(len(plan['tracks'])):
            args += [f'-disposition:a:{n}', 'default' if n == 0 else '0']
        # Название дорожки («LostFilm», «Оригинал») MP4 хранит не в title — его
        # mov-мультиплексор выбрасывает, — а в имени обработчика. Без этого на
        # приставке озвучки различались бы только языком.
        tags = plan.get('audio_tags') or []
        for n, i in enumerate(audio if audio is not None else range(len(tags))):
            t = tags[i] if i < len(tags) else {}
            if t.get('title'):
                args += [f'-metadata:s:a:{n}', 'title=' + t['title'], f'-metadata:s:a:{n}', 'handler_name=' + t['title']]
            if t.get('language'):
                args += [f'-metadata:s:a:{n}', 'language=' + t['language']]
    args += ['-sn', '-dn', '-map_chapters', '-1', '-movflags', '+faststart', dst]
    return args


def duration_of(path):
    out = subprocess.run(['ffprobe', '-v', 'error', '-show_entries', 'format=duration',
                          '-of', 'csv=p=0', path], capture_output=True, text=True).stdout.strip()
    try:
        return float(out)
    except ValueError:
        return 0.0


def hms(sec):
    sec = int(sec)
    return f'{sec // 3600}:{sec % 3600 // 60:02d}:{sec % 60:02d}'


def human(n):
    return f'{n / (1 << 20):.0f} МБ' if n < (1 << 30) else f'{n / (1 << 30):.1f} ГБ'


# «Season 02», «Сезон 2», «s02», «Season 1-3» — папка сезона и какие номера она
# допускает. Имя без слова про сезон (например «2009» или «Specials») номером не
# считаем: проверять там нечего.
# Разделитель между словом и номером — любой: «Season 02», «Season-1», «s.03».
SEASON_DIR = re.compile(r'(?:season|сезон|сез|\bs)[\s._-]*0*(\d{1,2})'
                        r'(?:\s*[-–—]\s*0*(\d{1,2}))?', re.I)
# «S01E02», «s1.e2», «1x02» — номер сезона из имени файла.
SEASON_FILE = (re.compile(r's\s*0*(\d{1,2})\s*[\s.\-_]*e\s*0*\d{1,3}', re.I),
               re.compile(r'(?<!\d)0*(\d{1,2})x\d{2}(?!\d)'))


def season_allowed(folder):
    """Номера сезонов, которые допускает имя папки, или None, если это не папка
    сезона и проверять нечего."""
    m = SEASON_DIR.search(folder)
    if not m:
        return None
    first = int(m.group(1))
    last = int(m.group(2)) if m.group(2) else first
    return set(range(min(first, last), max(first, last) + 1))


def season_of(name):
    """Номер сезона из имени файла или None, если в имени его нет."""
    for rx in SEASON_FILE:
        m = rx.search(name)
        if m:
            return int(m.group(1))
    return None


def season_mismatches(pairs):
    """Файлы, у которых номер сезона в имени спорит с папкой, куда они едут:
    (папка, номер в имени) → имена файлов. Так уехал первый сезон Misfits — шесть
    серий S01 легли в «Season 03», и в медиатеке первого сезона просто не стало:
    сезон для агента — это папка, имя файла он не разбирает."""
    bad = {}
    for dst in pairs:
        folder, name = os.path.basename(os.path.dirname(dst)), os.path.basename(dst)
        allowed, got = season_allowed(folder), season_of(name)
        if allowed and got is not None and got not in allowed:
            bad.setdefault((folder, got), []).append(name)
    return bad


def free_bytes(path):
    st = os.statvfs(path)
    return st.f_bavail * st.f_frsize


def pick_workdir():
    """Папка для временных MP4, если --workdir не задан: первая из WORKDIRS, в
    которую можно писать и где есть запас. Если запаса нет нигде — берём самую
    свободную из доступных: пусть лучше скрипт сам притормозит в ожидании
    отдачи, чем откажется стартовать."""
    free = []
    for path in WORKDIRS:
        if not (os.path.isdir(path) and os.access(path, os.W_OK)):
            continue
        n = free_bytes(path)
        if n >= WORKDIR_FREE:
            return path
        free.append((n, path))
    if free:
        n, path = max(free)
        log(f'мало места во всех рабочих папках, беру самую свободную: {path} ({human(n)})')
        return path
    sys.exit('нет рабочей папки для временных MP4: ни одна из ' + ', '.join(WORKDIRS) +
             ' не существует или недоступна для записи — задайте --workdir')


_print_lock = threading.Lock()


def log(msg):
    with _print_lock:
        print(time.strftime('%H:%M:%S ') + msg, flush=True)


def build_local(args, plan, audio, vfilter, crf, bitrate, dest_base, films):
    """--out: собрать MP4 в папку и оставить там. Без приставки, без удаления.

    Пишем в «имя.part.mp4» и переименовываем только после сверки длительности:
    иначе оборванная сборка лежала бы с честным именем, её скопировали бы
    вручную, а повторный запуск счёл бы файл готовым и пропустил."""
    started = time.time()
    ok, failed = 0, []
    try:
        for n, (src_file, rel, dst, info, p) in enumerate(plan, 1):
            os.makedirs(os.path.dirname(dst), exist_ok=True)
            # копия весит примерно как исходник — меньше этого места не начинаем
            if free_bytes(os.path.dirname(dst)) < info['size'] * 1.2:
                log(f'[{n}/{len(plan)}] в {args.out} мало места под {rel} ({human(info["size"])}) — останавливаюсь')
                failed.extend(r for _, r, _, _, _ in plan[n - 1:])
                break
            part = dst[:-4] + '.part.mp4'
            t0 = time.time()
            res = subprocess.run(ffmpeg_args(src_file, part, p, audio, vfilter, crf, bitrate,
                                             args.preset, args.tune),
                                 capture_output=True, text=True)
            got = duration_of(part) if os.path.exists(part) else 0
            if res.returncode != 0 or abs(got - info['duration']) > max(2.0, info['duration'] * 0.02):
                reason = res.stderr.strip()[:160] or f'длительность {got:.0f} вместо {info["duration"]:.0f} с'
                log(f'[{n}/{len(plan)}] ОШИБКА сборки {rel}: {reason}')
                failed.append(rel)
                if os.path.exists(part):
                    os.remove(part)
                continue
            os.replace(part, dst)
            ok += 1
            left = len(plan) - n
            eta = (time.time() - started) / n * left
            log(f'[{n}/{len(plan)}] собрано {rel} за {time.time() - t0:.0f} с: '
                f'{human(info["size"])} → {human(os.path.getsize(dst))}' +
                (f', осталось ~{hms(eta)}' if left else ''))
    except KeyboardInterrupt:
        log('прервано — недособранный файл убираю, готовые остаются')
        for _, _, dst, _, _ in plan:
            part = dst[:-4] + '.part.mp4'
            if os.path.exists(part):
                os.remove(part)

    log(f'итог: собрано {ok}, с ошибками {len(failed)}, времени {hms(time.time() - started)}')
    for rel in failed:
        print('   не вышло:', rel)
    if ok:
        where = CLIPS_ROOT if args.clips else FILMS_ROOT if films else (ANIME_ROOT if args.anime else SERIES_ROOT)
        print(f'готовое лежит в {dest_base}')
        print(f'на приставке это место — {where}/' + ('' if films else os.path.basename(dest_base) + '/'))
    print('оригиналы на месте, их никто не трогал')


def main():
    ap = argparse.ArgumentParser(description='Сериал или фильм на медиасервер: план, сборка MP4, отдача')
    ap.add_argument('path', help='папка сериала (внутри — папки сезонов) или файл фильма')
    ap.add_argument('--audio', default='all',
                    help='звуковые дорожки: «0», несколько «0,11» или «all» (по умолчанию)')
    ap.add_argument('--scale', default='',
                    help='уменьшить картинку: «720p», «1280x720» или «70%%» (видео пойдёт заново)')
    ap.add_argument('--crf', type=int, default=None,
                    help='качество при перекодировании, 18 (лучше) … 28 (мельче файл); по умолчанию 21')
    ap.add_argument('--preset', default='veryfast',
                    help='пресет x264: veryfast (по умолчанию), fast, medium, slow — медленнее, но плотнее')
    ap.add_argument('--bitrate', default='',
                    help='битрейт видео вместо качества: «4M», «2500k» — файл выйдет заданного размера')
    ap.add_argument('--dest-root', default='', help=f'библиотека на той стороне '
                    f'(сериалы — {SERIES_ROOT}, фильмы — {FILMS_ROOT})')
    ap.add_argument('--workdir', default='',
                    help='где собирать временные MP4 (по умолчанию первая подходящая '
                         'из ' + ', '.join(WORKDIRS) + ')')
    ap.add_argument('--only', default='', help='только пути с этой подстрокой (например "Season 02")')
    ap.add_argument('--films', action='store_true',
                    help='папка — не сериал, а набор фильмов: каждый файл отдельной плиткой')
    ap.add_argument('--tune', default='', choices=['', 'film', 'animation', 'grain', 'stillimage'],
                    help='настройка x264 под материал: animation для аниме и мультфильмов')
    ap.add_argument('--replace', action='store_true',
                    help='перезаписать то, что уже лежит на той стороне (по умолчанию такое пропускается)')
    ap.add_argument('--h264', action='store_true',
                    help='привести видео к h264: hevc, av1 и vp9 перекодировать, даже если '
                         'их можно было скопировать (на приставке играют, в браузере '
                         'компьютера нет); готовый h264 по-прежнему копируется'),
    ap.add_argument('--anime', action='store_true',
                    help=f'сериал едет в библиотеку аниме ({ANIME_ROOT}), а не к сериалам')
    ap.add_argument('--name', default='', help='фильм: имя на той стороне, например "Джентльмены (2019)"')
    ap.add_argument('--clips', action='store_true',
                    help=f'в «Видеоролики» ({CLIPS_ROOT}) папкой — см. --folder')
    ap.add_argument('--folder', default='',
                    help='с --clips: имя папки на той стороне (по умолчанию — имя файла или папки)')
    ap.add_argument('--split', type=int, default=0, metavar='МИН',
                    help='с --clips: резать каждый файл на части по столько минут, без перекодирования')
    ap.add_argument('--retries', type=int, default=3, help='попыток отдачи на файл')
    ap.add_argument('--as-is', action='store_true',
                    help='отправить, даже если сезон в имени файла спорит с папкой')
    ap.add_argument('--out', default='',
                    help='только собрать MP4 в эту папку — на приставку не отправлять и не '
                         'удалять (раскладка та же, что на той стороне: сериал — папкой с сезонами)')
    ap.add_argument('--dry-run', action='store_true', help='только показать план')
    args = ap.parse_args()
    if (args.split or args.folder) and not args.clips:
        sys.exit('--split и --folder работают только с --clips')
    if args.clips and (args.films or args.anime):
        sys.exit('--clips не сочетается с --films и --anime')
    if args.split and args.split < 5:
        sys.exit('--split: часть не короче 5 минут')
    if args.out:
        if args.dest_root:
            sys.exit('--out и --dest-root вместе не бывают: с --out на ту сторону ничего не едет')
        args.out = os.path.abspath(args.out)
        if not os.path.isdir(args.out):
            sys.exit('нет такой папки: ' + args.out)
    else:
        # рабочая папка нужна только для временных MP4 перед отдачей
        args.workdir = args.workdir or pick_workdir()

    audio = parse_audio(args.audio)
    vfilter, scale_label, scale_factor = parse_scale(args.scale)
    bitrate = parse_bitrate(args.bitrate)
    # качество просят изменить — значит, видео в любом случае пойдёт заново
    rescale = bool(vfilter) or bool(bitrate) or args.crf is not None
    crf = 21 if args.crf is None else args.crf
    src = os.path.abspath(args.path.rstrip('/'))
    is_film = os.path.isfile(src)
    if is_film:
        # куда ляжет, спросим у той стороны — ниже, когда будет связь
        root, files, dest_base = os.path.dirname(src), [src], ''
        if args.clips:
            is_film = False  # ролик едет папкой, а не плиткой фильма
    elif os.path.isdir(src) and args.films:
        # набор фильмов: сама папка на ту сторону не едет, каждый файл — плитка
        root, files, dest_base = src, collect(src, args.only), ''
    elif os.path.isdir(src):
        # куда ляжет сериал, спросим у той стороны — ниже, когда будет связь
        root, files, dest_base = src, collect(src, args.only), ''
    else:
        sys.exit('нет такого файла или папки: ' + src)
    if not files:
        sys.exit('видеофайлов не найдено')

    # папка на той стороне: у роликов — --folder или имя файла без расширения
    clips_folder = safe_name((args.folder or os.path.splitext(os.path.basename(src))[0]) if args.clips
                             else os.path.basename(src))
    remote = None
    if args.out:
        # Раскладка та же, что легла бы на приставке: фильмы — прямо в папку,
        # сериал — своей папкой с сезонами. Тогда готовое копируется любым
        # способом как есть, целой папкой, и сезоны не перепутаются.
        dest_base = args.out if (is_film or args.films) else os.path.join(args.out, clips_folder)
        there = {os.path.join(d, f) for d, _, fs in os.walk(dest_base) for f in fs if f.endswith('.mp4')}
    else:
        rr = load('recode_remote', 'recode-remote.py')
        remote = rr.Remote(*rr.load_access())
        if not remote.wait_online(patience=300):
            sys.exit('медиасервер недоступен')
        if not dest_base:
            if args.clips:
                dest_base = clips_dest(clips_folder, args.dest_root)
            elif is_film or args.films:
                dest_base = films_dest(remote, args.dest_root)
            elif args.anime:
                dest_base = anime_dest(remote, os.path.basename(src), args.dest_root)
            else:
                dest_base = series_dest(remote, os.path.basename(src), args.dest_root)
        rc, out, _ = remote.run(f'find {shlex.quote(dest_base)} -name "*.mp4" 2>/dev/null')
        there = set(out.split('\n')) if rc == 0 else set()

    # --- план ---
    plan, skipped, unusable = [], 0, []
    kinds = Counter()
    total_dur = total_size = 0
    for f in files:
        rel = os.path.relpath(f, root)
        name = (args.name if is_film and args.name else
                film_name(f) if args.films and not is_film else os.path.splitext(rel)[0])
        name = '/'.join(safe_name(x) for x in name.split('/'))
        dst = dest_base + '/' + (name[:-4] if name.lower().endswith('.mp4') else name) + '.mp4'
        if args.split:
            info = probe(f)
            p = plan_file(info, audio, rescale, args.h264)
            if p is None:
                unusable.append(rel)
                continue
            parts = split_parts(info['duration'], args.split)
            stem = '' if len(files) == 1 else os.path.splitext(os.path.basename(f))[0] + ' — '
            for k, (start, length) in enumerate(parts, 1):
                label = ('Часть' if not stem else 'часть') + \
                    f' {k:0{max(2, len(str(len(parts))))}d} ({clock(start)}–{clock(start + length)})'
                pdst = os.path.dirname(dst) + '/' + stem + label + '.mp4'
                if pdst in there and not args.replace:
                    skipped += 1
                    continue
                pinfo = dict(info, duration=length, size=int(info['size'] * length / max(info['duration'], 1)))
                pp = dict(p, cut=(start, length))
                total_dur += length
                total_size += pinfo['size']
                kinds[(f'видео {info["vcodec"]} {info["height"]}p — ' + ('копия' if p['vcopy'] else 'ПЕРЕКОДИРОВАНИЕ'),
                       'звук — ' + ('копия' if p['acopy'] else 'в AAC стерео') + f', частями по {args.split} мин')] += 1
                plan.append((f, rel + ' · ' + label, pdst, pinfo, pp))
            continue
        if dst in there and not args.replace:
            skipped += 1
            continue
        info = probe(f)
        p = plan_file(info, audio, rescale, args.h264)
        if p is None:
            unusable.append(rel)
            continue
        total_dur += info['duration']
        total_size += info['size']
        audio_all = ', '.join(f'{c} {ch}к' for c, ch in info['audio'])
        taken = ('все дорожки' if audio is None else
                 f'дорожка {audio[0]}' if len(audio) == 1 else 'дорожки ' + ', '.join(map(str, audio)))
        again = ('ПЕРЕКОДИРОВАНИЕ в h264' + (f' до {scale_label}' if scale_label else '') +
                 (f', {bitrate / 1e6:.1f} Мбит/с' if bitrate else f', crf {crf}') +
                 (f', {args.preset}' if args.preset != 'veryfast' else '') +
                 (f', tune {args.tune}' if args.tune else ''))
        # копия hevc бережёт время и качество, но в браузере компьютера такой
        # файл открывается со звуком и чёрным экраном — там этого кодека нет
        only_tv = ' (играет только на приставке, в браузере компьютера нет — --h264)' \
            if p['vcopy'] and info['vcodec'] == 'hevc' else ''
        kinds[(f'видео {info["vcodec"]} {info["height"]}p — ' + ('копия' + only_tv if p['vcopy'] else again),
               f'звук [{audio_all}], {taken} — ' + ('копия' if p['acopy'] else 'в AAC стерео'))] += 1
        plan.append((f, rel, dst, info, p))

    kind = 'видеоролики' if args.clips else 'фильм' if is_film else ('набор фильмов' if args.films else
                                    ('аниме' if args.anime else 'сериал'))
    log(f'{kind} «{os.path.basename(src)}» → {dest_base}')
    if (args.films and not is_film) or args.split:
        for _, _, dst, _, _ in plan[:12]:
            print('   →', os.path.basename(dst))
    log(f'файлов {len(files)}: {"к сборке" if args.out else "к отправке"} {len(plan)} '
        f'({human(total_size)}, {hms(total_dur)} видео), '
        f'уже на месте {skipped}' + (f', не годятся {len(unusable)}' if unusable else '') +
        (' — уже лежащее ПЕРЕЗАПИСЫВАЕТСЯ (--replace)' if args.replace else '') +
        (' — только сборка, на приставку ничего не едет (--out)' if args.out else ''))
    for (v, a), n in kinds.most_common():
        print(f'   {n} × {v}; {a}')
    if plan:
        # Замеры на i7-11370H, x264 veryfast: перекодирование стоит и раскодировать
        # исходник, и сжать результат, поэтому в оценке два слагаемых — по
        # мегапикселям входа и выхода. 1080p→1080p идёт вчетверо быстрее реального
        # времени, 1080p→720p лишь немногим быстрее (раскодирование то же), а
        # мелкий 720×304 — в тридцать раз. Размер на выходе — около 3,5 Мбит/с на
        # 1080p при crf 21. Копия упирается в чтение исходника (переносной
        # USB-диск ~25 МБ/с вместе со сборкой звука), отдача по вайфаю ~25 МБ/с.
        # Сборка и отдача идут параллельно — общее время близко к большей из двух.
        build = send = 0
        for _, _, _, i, p in plan:
            src_mp = max(0.2, i['width'] * i['height'] / 1e6)
            dst_mp = src_mp * scale_factor
            if p['vcopy']:
                build += i['size'] / (25 << 20)
                send += i['size'] * 0.95 / (25 << 20)
            else:
                slow = {'veryfast': 1, 'faster': 1.4, 'fast': 1.9, 'medium': 2.8, 'slow': 5.5}.get(args.preset, 1)
                build += i['duration'] * 24 * (src_mp * 0.0044 + dst_mp * 0.0028 * slow)
                out_bits = bitrate if bitrate else (dst_mp / 1.55) * 3.5e6
                send += i['duration'] * out_bits / 8 / (25 << 20)
        if args.out:
            print(f'   оценка: около {hms(build * 1.15)} (только сборка)')
        else:
            print(f'   оценка: около {hms(max(build, send) * 1.15)} '
                  f'(сборка ~{hms(build)}, передача ~{hms(send)}, идут параллельно)')
    for rel in unusable:
        print('   не годится (нет видео или нет такой дорожки):', rel)
    bad = {} if (is_film or args.films or args.clips) else season_mismatches([d for _, _, d, _, _ in plan])
    if bad:
        for (folder, got), names in sorted(bad.items()):
            print(f'   ⚠ сезоны не сходятся: папка «{folder}», а в именах S{got:02d} — файлов {len(names)}')
            for name in names[:4]:
                print('      ', name)
            if len(names) > 4:
                print(f'       …и ещё {len(names) - 4}')
        print('   Сезон в медиатеке — это папка, имя файла агент не разбирает: такой сезон\n'
              '   не появится отдельно, а серии окажутся внутри чужого. Разложите файлы по\n'
              '   папкам сезонов или повторите с --as-is, если так и надо.')
        if not args.as_is:
            if remote:
                remote.close()
            sys.exit(2)
    if args.dry_run or not plan:
        if remote:
            remote.close()
        return
    if args.out:
        build_local(args, plan, audio, vfilter, crf, bitrate, dest_base, is_film or args.films)
        return

    spool = os.path.join(args.workdir, '.spool-series')
    os.makedirs(spool, exist_ok=True)
    ready = queue.Queue(maxsize=1)  # один готовый файл ждёт, пока уезжает другой
    stats = {'ok': 0, 'failed': []}
    stop = threading.Event()
    started = time.time()

    def encoder():
        try:
            for n, (src_file, rel, dst, info, p) in enumerate(plan, 1):
                if stop.is_set():
                    break
                # места мало — ждём, пока отдача освободит (исходник на месте, готового нет)
                while free_bytes(args.workdir) < info['size'] * 1.2 and not ready.empty() and not stop.is_set():
                    time.sleep(10)
                # у частей имя берём из dst: в rel после «.mkv» идёт « · Часть …»,
                # и splitext дал бы всем частям одно имя
                stem = os.path.basename(dst)[:-4] if p.get('cut') else os.path.splitext(rel)[0]
                local = os.path.join(spool, re.sub(r'[/\\]', '__', stem) + '.mp4')
                t0 = time.time()
                res = subprocess.run(ffmpeg_args(src_file, local, p, audio, vfilter, crf, bitrate,
                                                 args.preset, args.tune),
                                     capture_output=True, text=True)
                got = duration_of(local) if os.path.exists(local) else 0
                if res.returncode != 0 or abs(got - info['duration']) > max(2.0, info['duration'] * 0.02):
                    want = info['duration']
                    reason = res.stderr.strip()[:160] or f'длительность {got:.0f} вместо {want:.0f} с'
                    log(f'[{n}/{len(plan)}] ОШИБКА сборки {rel}: {reason}')
                    stats['failed'].append(rel)
                    if os.path.exists(local):
                        os.remove(local)
                    continue
                dt = time.time() - t0
                log(f'[{n}/{len(plan)}] собрано {rel} за {dt:.0f} с: {human(info["size"])} → {human(os.path.getsize(local))}')
                ready.put((n, rel, dst, local))
        finally:
            ready.put(DONE)

    def uploader():
        up = rr.Remote(*rr.load_access())
        try:
            while True:
                item = ready.get()
                if item is DONE:
                    return
                n, rel, dst, local = item
                try:
                    sent, note = False, ''
                    for attempt in range(1, args.retries + 1):
                        try:
                            up.run('mkdir -p ' + shlex.quote(os.path.dirname(dst)))
                            tmp = dst + '.part'
                            t0 = time.time()
                            size = os.path.getsize(local)
                            if up.push(local, tmp) == 0 and up.size(tmp) == size:
                                up.run(f'mv -f {shlex.quote(tmp)} {shlex.quote(dst)}')
                                sent = True
                                dt = time.time() - t0
                                note = f'{dt:.0f} с ({size / (1 << 20) / max(dt, 1):.0f} МБ/с)'
                                break
                            note = 'размер на той стороне не сошёлся'
                            up.run('rm -f ' + shlex.quote(tmp))
                        except rr.Remote.BROKEN as e:
                            note = f'{type(e).__name__}: {e}'
                            # сеть пропала надолго — ждём её, а не валим файл за файлом
                            if not up.wait_online(stop):
                                stop.set()
                                break
                        time.sleep(5 * attempt)
                    if sent:
                        stats['ok'] += 1
                        left = len(plan) - n
                        eta = (time.time() - started) / n * left
                        log(f'[{n}/{len(plan)}] отдано {rel}: {note}' + (f', осталось ~{hms(eta)}' if left else ''))
                    else:
                        log(f'[{n}/{len(plan)}] ОШИБКА отдачи {rel}: {note}')
                        stats['failed'].append(rel)
                finally:
                    if os.path.exists(local):
                        os.remove(local)
        finally:
            up.close()

    remote.close()
    threads = [threading.Thread(target=encoder, daemon=True), threading.Thread(target=uploader, daemon=True)]
    for t in threads:
        t.start()
    try:
        for t in threads:
            while t.is_alive():
                t.join(timeout=1)
    except KeyboardInterrupt:
        log('прервано — дожидаюсь уборки временных файлов')
        stop.set()
        for t in threads:
            t.join(timeout=120)

    log(f'итог: отдано {stats["ok"]}, с ошибками {len(stats["failed"])}, времени {hms(time.time() - started)}')
    for rel in stats['failed']:
        print('   не вышло:', rel)
    print('оригиналы на месте, их никто не трогал')


if __name__ == '__main__':
    main()
