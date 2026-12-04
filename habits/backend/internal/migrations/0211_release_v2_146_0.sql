-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.146.0',
  '2026-12-03',
  'Пульт ТВ — «Продолжить» у роликов, видео в альбомах, длинные записи частями',
  E'Пульт ТВ. У видеороликов свой ряд «Продолжить» в разделе «Видеоролики», на странице папки — «▶ Продолжить: …» и отметка, где остановились. В «Фото и видео» место в ролике запоминается и в галерее, и на плитке; с плитки снимок открывается сразу во весь экран, ролик — в плеере с кнопками, «⏮ назад»/«⏭ дальше» листают альбом, «Назад» или Esc — обратно к плитке. Видеоролики переехали на большой диск.',
  E'Медиаагент: progress kind clips (библиотеки clips/photo), свой предел 20, фильтр закрытых папок в GET /api/progress; player.html — ряд «Продолжить» в разделе clips, clips-resume, savePfVideo, playPhotoVideo/photoNavStep. send-series.py: --clips, --folder, --split N (без перекодирования), safe_name для exFAT.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.146.0';
