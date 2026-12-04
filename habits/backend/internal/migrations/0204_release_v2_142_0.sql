-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.142.0',
  '2026-12-02',
  'Пульт ТВ — постеры и обложки из интернета с выбором',
  E'Пульт ТВ. Постер фильма или сериала и обложку музыкального альбома теперь можно найти в интернете и выбрать: в админке кнопка «🖼 Постер» (и «🌐 Найти в интернете» при выборе обложки) показывает картинки из IMDb, TVmaze, iTunes, Deezer, Википедии и свободных каталогов с названием, годом и источником — нажмите на нужную. Тот же поиск есть для постеров планов и материалов фильма.',
  E'Медиаагент: imagesearch.go — GET /api/admin/imagesearch?id=&q= (IMDb, TVmaze, iTunes, Deezer, Википедия ru/en, Commons, Openverse, свой SearXNG по searxng в конфиге), выбор — POST /api/admin/image с {url} (только адреса из выдачи, WebP → PNG ffmpeg). Страница: renderPickerWeb, «🖼 Постер» открывает поиск, «🔄 Автоматически» — прежний сброс.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.142.0';
