package ui

import (
	"net/http"
	"slices"

	clientapi "health-receiver/internal/api"
)

// screen serves GET /api/screens/{key}. Until the screen composers land
// (plan docs/ai-plans/2026-12-11-server-driven-blocks.md, unit U2) every
// screen answers enabled=false, which tells clients to show their built-in
// screen and drop any stored copy.
func (h *Handler) screen(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !slices.Contains(clientapi.ScreenKeys, key) {
		jsonError(w, "unknown screen key", http.StatusNotFound)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	jsonResponse(w, clientapi.ScreenView{Key: key, Enabled: false, Blocks: []clientapi.ScreenBlock{}})
}
