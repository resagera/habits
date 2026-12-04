-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.143.0',
  '2026-12-02',
  'Пульт ТВ — что сделать с фильмом из фильмографии',
  E'Пульт ТВ. Если в фильмографии актёра нажать на фильм, которого нет в медиатеке, откроется окно: добавить в план (сразу с описанием и актёрами), открыть подробную карточку, посмотреть трейлер прямо на ТВ, перейти к актёрам фильма, узнать, где его посмотреть (IMDb, Кинопоиск, онлайн-кинотеатры), или получить описание и ссылки в Telegram.',
  E'Медиаагент: wfilm.go — GET /api/wfilm (Wikidata по Q-id, ссылки по свойствам, кэш wfilms/), POST /api/admin/plans/fromfilm, GET /api/wfilm/trailer (yt-dlp: 720p H.264 + русский звук, склейка в MP4, кэш trailers/ на 10 штук) и /trailer/{qid}, POST /api/wfilm/send (notify). Страница: окно действий, экраны wfilm/wcast/wlinks, трейлер в плеере без прогресса.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.143.0';
