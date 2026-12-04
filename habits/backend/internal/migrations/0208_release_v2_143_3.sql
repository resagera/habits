-- +goose Up
-- Запись релиза в журнал (notified_at NULL — бот уведомит админа на старте).
-- +goose StatementBegin
INSERT INTO releases (version, released_on, title, public_notes, tech_notes) VALUES (
  '2.143.3',
  '2026-12-02',
  'Пульт ТВ — Esc выходит из полного экрана',
  E'Пульт ТВ на компьютере: Esc выходит из полноэкранного видео так же, как «Назад» на пульте. Раньше видео оставалось растянутым на всё окно.',
  E'Медиаагент, player.html: fullscreenchange — выход из родного полного экрана снимает режим theater (кроме слайд-шоу паузы).'
);
-- +goose StatementEnd

-- +goose Down
DELETE FROM releases WHERE version = '2.143.3';
