-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.140.0',
  '2026-11-30',
  'Пульт ТВ — переводы названий и годы',
  E'Пульт ТВ. Названия фильмов и сериалов теперь на выбранном языке: кнопка «RU» в шапке плеера переключает язык. Это прокатные названия из интернета, а не перевод. После названия всегда стоит год, а на кнопках сезонов — год выхода сезона. В админке появилась вкладка «Переводы»: таблица всех фильмов и сериалов, где любое название и год можно поправить, и список языков.',
  E'Медиаагент: titles.go — titles.json (langs + items по пути, moveMemory), названия из Wikidata (labels, sitelinks, P1476) по Q-id описания, годы сезонов из TVmaze; GET /api/catalog?lang= (имя на языке + год, годы сезонов), GET /api/langs, /api/admin/titles (GET/PUT, fetch, run, langs, seasons), работа тихих часов titles. Страница: #langbtn, htv.lang, catalogURL(), вкладка админки «Переводы».'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.140.0';
