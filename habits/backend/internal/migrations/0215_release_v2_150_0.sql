-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.150.0',
  '2026-12-04',
  'Пульт ТВ — состав полной копии и скачивание',
  E'Пульт ТВ. Полную копию медиаагента можно настроить и скачать: в админке («Сервис» → «⚙ Состав и скачать») видно, из чего она складывается и сколько весит каждая часть, любую можно убрать галочкой — и для кнопки, и для еженедельной сборки. Там же готовые копии с кнопкой «⬇ Скачать».',
  E'Медиаагент: fullparts.go — части bin/config/system/sidecars/cache/cache/<папка>, список убранного в fullbackup.json, SKIPPED в manifest.env; GET/PUT /api/admin/backup/full, POST /api/admin/backup/full/link → api/backup/full/dl?t= (30 мин, Range); install.sh — неполные копии, кэш по верхним папкам.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.150.0';
