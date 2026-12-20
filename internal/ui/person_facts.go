package ui

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/storage"
)

func (h *Handler) personFacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	db := h.tenantDB(r)
	ctx := r.Context()
	var err error
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		lang := supportedLang(r.URL.Query().Get("lang"))
		facts, err := db.PersonFacts(ctx, db.TodayContext(ctx), lang)
		if err != nil {
			jsonError(w, "failed to load person facts", http.StatusInternalServerError)
			return
		}
		jsonResponse(w, clientapi.PersonFactsResponse{Facts: facts, Options: storage.PersonFactOptions(lang)})
		return
	case http.MethodPost:
		var fields map[string]json.RawMessage
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		if dec.Decode(&fields) != nil || dec.Decode(new(any)) != io.EOF {
			jsonError(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		var req clientapi.PersonFactRequest
		// Only omission selects the default. Explicit null is not a duration.
		if raw, ok := fields["days"]; ok {
			if json.Unmarshal(raw, &req.Days) != nil || req.Days == nil {
				jsonError(w, "invalid days", http.StatusBadRequest)
				return
			}
			delete(fields, "days")
		}
		if len(fields) != 1 || json.Unmarshal(fields["code"], &req.Code) != nil || req.Code == "" {
			jsonError(w, "invalid person fact", http.StatusBadRequest)
			return
		}
		err = db.AddPersonFact(ctx, req.Code, req.Days)
	case http.MethodDelete:
		id, parseErr := uuid.Parse(r.PathValue("id"))
		if parseErr != nil || id == uuid.Nil {
			http.NotFound(w, r)
			return
		}
		err = db.ForgetPersonFact(ctx, id)
	}
	switch {
	case errors.Is(err, storage.ErrPersonFactInvalid):
		jsonError(w, "invalid code or days", http.StatusBadRequest)
	case errors.Is(err, pgx.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		jsonError(w, "failed to update person facts", http.StatusInternalServerError)
	default:
		h.triggerCheckinRefresh(db, h.tenantSchema(r))
		jsonResponse(w, clientapi.SettingsUpdateResponse{Status: "ok"})
	}
}
