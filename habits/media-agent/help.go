package main

import (
	_ "embed"
	"net/http"
)

// Справка по медиатеке: кнопка «📖 Справка» на вкладке «Обслуживание».
// Кусок HTML из разделов <section data-title="…">; страница вставляет его в
// админку и листает пультом по абзацам. Секретов в нём нет, поэтому без PIN.
//
//go:embed help.html
var helpHTML []byte

func (s *server) helpPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(helpHTML)
}
