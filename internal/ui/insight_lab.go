package ui

import (
	"context"
	"encoding/json"
	"errors"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
	"io"
	"mime"
	"net/http"
	"time"
)

func (h *Handler) adminInsightLab(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	db := h.tenantDB(r)
	schema := h.tenantSchema(r)
	if db == nil || !ctxdb.IsAdminFromContext(r.Context()) || !db.LabAllowed(r.Context(), schema) {
		http.Error(w, "forbidden", 403)
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" || r.URL.RawQuery != "" {
		http.Error(w, "invalid request", 400)
		return
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	d.DisallowUnknownFields()
	var q storage.InsightLabRequest
	if d.Decode(&q) != nil || d.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid request", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 95*time.Second)
	defer cancel()
	out, err := db.InsightLab(ctx, schema, h.mgr.AIDefaultsFor(ctx, schema), q)
	switch {
	case errors.Is(err, storage.ErrJournalForbidden):
		http.Error(w, "forbidden", 403)
	case errors.Is(err, storage.ErrLabInvalid):
		http.Error(w, "invalid settings", 400)
	case errors.Is(err, storage.ErrLabBusy):
		http.Error(w, "comparison in progress", 409)
	case errors.Is(err, storage.ErrLabMissing):
		http.Error(w, "missing facts or provider", 422)
	case err != nil:
		http.Error(w, "lab unavailable", 503)
	default:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}
}
