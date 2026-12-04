-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.149.0',
  '2026-12-04',
  'Пульт ТВ — полная копия медиаагента',
  E'Пульт ТВ. Раз в неделю медиаагент сам собирает на большой диск полную копию: данные, сам агент и скрипты, настройки, службу, постеры и описания рядом с фильмами, настройки nginx. Внутри — установщик и инструкция, чтобы поднять агент на чистой машине. Хранятся три последние, наружу копия не уезжает. Собрать сразу — кнопка в админке.',
  E'Медиаагент: fullbackup.go — tar.gz в <backup_dir>/full (3 шт., раз в неделю из maintWorker), install.sh вшит (go:embed), manifest.env, home/bin, home/config, home/systemd, cache целиком, sidecars по полным путям, system (nginx, disk-watch, fstab); POST /api/admin/backup/full, last_full* в maint.json.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.149.0';
