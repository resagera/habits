-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.141.0',
  '2026-12-02',
  'Пульт ТВ — поиск в админке, обложки плейлистов, справка',
  E'Пульт ТВ. В админке медиатеки появился поиск по фильмам и сериалам — по имени файла и по названиям на любом языке. Своим плейлистам можно поставить обложку. Если у файла непонятное имя, впишите во вкладке «Переводы» настоящее название — агент сразу найдёт описание и постер. На вкладке «Обслуживание» — «📖 Справка» по всем возможностям медиатеки и админки.',
  E'Медиаагент: searchTries/findByManualTitle (ручные названия из «Переводов» первыми в поиске описания и постера, фоновый поиск после правки), names в строках /api/admin/titles, обложка плейлиста (coverDest, playlists/<id>.jpg, /poster/{id}), GET /api/help (go:embed help.html), titlesStore.get — копии, ensureCast не пишет описание исчезнувшей плитки. Страница: adminState.q, adSearchCard/adMatch, adPlaylists, renderAdminHelp.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.141.0';
