-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.143.1',
  '2026-12-02',
  'Пульт ТВ — трейлер: видно, что происходит, и ищется русский',
  E'Пульт ТВ. После нажатия «▶ Трейлер» на экране окно с ходом работы: ищу, что нашлось, сколько скачано, склеиваю — и кнопка «Отмена». Трейлер ищется на русском: из найденного на YouTube выбирается русский дубляж, а не официальный английский ролик; обзоры и реакции не берутся.',
  E'Медиаагент: трейлер — фоновая задача (trailerJobs: stage/pct/found/error), GET /api/wfilm/trailer опрашивается, POST /api/wfilm/trailer/cancel; поиск ytsearch8 «… трейлер на русском» + выбор trailerScore; ход скачивания — --progress-template yt-dlp. Страница: окно хода wfilmTrailer.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.143.1';
