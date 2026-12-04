-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.147.0',
  '2026-12-04',
  'Пульт ТВ — меню разделов',
  E'Пульт ТВ. Вместо кнопки «Главная» — «☰ Меню»: слева выезжает панель со всеми разделами медиатеки и числом в каждом, нажатие сразу ведёт к разделу (свёрнутый разворачивается) — откуда угодно, даже из плеера. «🏠 Главная» — первая строка меню. Закрыть — «Назад», Esc или нажатием мимо панели.',
  E'Медиаагент, player.html: #nav/#navpanel, homeSections() по условиям renderHome, navJump() (goHome → развернуть → прокрутить → фокус), закрытие в goBack/habitsBack/keydown, focusables ограничены панелью; setMode/goHome возвращают промис загрузки.'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.147.0';
