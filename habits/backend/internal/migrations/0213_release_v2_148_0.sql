-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.148.0',
  '2026-12-04',
  'Пульт ТВ — выгрузка фильмографий актёров',
  E'Пульт ТВ. Медиатека сама собирает фильмографии своих актёров: по вечерам и ночам агент медленно обходит актёров из описаний фильмов и сериалов и сохраняет карточку каждого найденного фильма и сериала (название, год, жанры, оценки, описание, постер, ссылки, трейлер, состав) в папку unload-films. Темп медленный, чтобы источник не закрыл доступ. В админке видно, сколько обойдено, можно поменять часы или запустить сразу.',
  E'Медиаагент: unload.go — отдельный обходчик с окном 20:00–07:00 (unload.json), карточки unload-films/<Q>.json, wbgetentities по 20 (getJSONLimit 16 МБ), подписи по 50, статьи по 20, паузы 2 с / 8 с (SPARQL, клиент на 45 с), 429/503/403 → пауза 30 мин ×2 до 6 ч; GET/PUT /api/admin/unload, POST /api/admin/unload/run; unload-films вне копии разметки; filmographyCached/filmographyFetch.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.148.0';
