package ui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
)

// Do not use the cross-profile admin resolver here, even for detail reads.
func (h *Handler) adminInsightJournal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	db := h.tenantDB(r)
	if db == nil || !ctxdb.IsAdminFromContext(r.Context()) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	q, ok := parseJournalQuery(r.URL.RawQuery)
	if !ok {
		http.Error(w, "invalid journal query", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	page, err := db.InsightJournal(ctx, h.tenantSchema(r), q)
	if errors.Is(err, storage.ErrJournalForbidden) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, "journal unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func parseJournalQuery(raw string) (storage.InsightJournalQuery, bool) {
	var q storage.InsightJournalQuery
	v, err := url.ParseQuery(raw)
	if err != nil {
		return q, false
	}
	for k, values := range v {
		if len(values) != 1 {
			return q, false
		}
		x := values[0]
		switch k {
		case "id", "cursor":
			id, err := uuid.Parse(x)
			if err != nil || id == uuid.Nil || id.String() != x {
				return q, false
			}
			if k == "id" {
				if len(v) != 1 {
					return q, false
				}
				q.ID = x
			} else {
				q.Cursor = x
			}
		case "from", "to":
			if _, err := time.Parse(time.DateOnly, x); err != nil {
				return q, false
			}
			if k == "from" {
				q.From = x
			} else {
				q.To = x
			}
		case "slot":
			switch x {
			case "overall", "sleep", "recovery", "energy", "workout":
				q.Slot = x
			default:
				return q, false
			}
		case "outcome":
			switch x {
			case "saved", "rejected", "failed", "superseded", "empty", "pending":
				q.Outcome = x
			default:
				return q, false
			}
		default:
			return q, false
		}
	}
	return q, q.To == "" || q.From <= q.To
}
