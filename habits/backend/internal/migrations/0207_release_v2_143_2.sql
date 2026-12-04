-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.143.2',
  '2026-12-02',
  'Пульт ТВ — по ссылке в «Фото и видео» качается видео',
  E'Пульт ТВ, админка. «⬇ По ссылке» в папку «Фото и видео» (и в фильмы, ролики, аниме) теперь качает видео в mp4 до 1080p. Раньше туда ложился только звук, который этот раздел не показывает, и папка выглядела пустой. В музыку по-прежнему качается звук.',
  E'Медиаагент: fetchItem.Video по разделу папки (fetchWantsVideo — всё, кроме music), yt-dlp -f fetchVideoFormat --merge-output-format mp4, collectFetched берёт videoExt и пропускает половинки .fNNN; GET /api/admin/fetch?id= отдаёт video.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.143.2';
