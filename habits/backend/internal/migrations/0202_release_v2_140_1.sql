-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.140.1',
  '2026-11-30',
  'Пульт ТВ — названия без уточнений',
  E'Пульт ТВ. Из найденных названий фильмов и сериалов убраны лишние пометки вроде «(фильм, 2007)» или «(сериал)».',
  E'Медиаагент: cleanWikiTitle — подписи Wikidata и заголовки статей теряют уточнение в скобках в конце (фильм/сериал/аниме/film/series/год); «(Volume 1)» остаётся.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.140.1';
