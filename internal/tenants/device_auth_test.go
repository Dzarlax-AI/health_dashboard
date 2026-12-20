package tenants

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"health-receiver/internal/api"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
)

type deviceRegistry struct {
	schemaRegistry
	id uuid.UUID
}

func (s *deviceRegistry) GetDeviceKey(_ context.Context, key string) (registry.DeviceAccess, error) {
	if key != "hdk_read" && key != "hdk_full" {
		return registry.DeviceAccess{}, registry.ErrUserNotFound
	}
	return registry.DeviceAccess{ID: s.id, Schema: "health_owner", Scope: strings.TrimPrefix(key, "hdk_")}, nil
}

func (*deviceRegistry) GetByAPIKey(_ context.Context, key string) (*registry.User, error) {
	if key != "shared" {
		return nil, registry.ErrUserNotFound
	}
	return &registry.User{SchemaName: "health_owner", IsAdmin: true}, nil
}

func TestDeviceKeyOperations(t *testing.T) {
	doc, err := api.GenerateOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Paths map[string]map[string]json.RawMessage
	}
	if err = json.Unmarshal(doc, &spec); err != nil {
		t.Fatal(err)
	}
	m := New(nil, "")
	id := uuid.New()
	m.reg = &deviceRegistry{id: id}
	db := &storage.DB{}
	m.tenants["health_owner"] = &entry{db: db}
	next := func(w http.ResponseWriter, r *http.Request) {
		if ctxdb.FromContext(r.Context()) != db || ctxdb.SchemaFromContext(r.Context()) != "health_owner" || ctxdb.IsAdminFromContext(r.Context()) {
			t.Fatal("wrong tenant or admin")
		}
		w.WriteHeader(204)
	}
	check := func(method, path string, full, read bool) {
		t.Helper()
		for _, tc := range []struct {
			key     string
			allowed bool
		}{{"shared", true}, {"hdk_full", full}, {"hdk_read", read}, {"hdk_revoked", false}} {
			r := httptest.NewRequest(method, strings.ReplaceAll(path, "{device_id}", id.String()), nil)
			r.Pattern = method + " " + path
			r.SetPathValue("device_id", id.String())
			r.Header.Set("X-API-Key", tc.key)
			w := httptest.NewRecorder()
			m.IngestAuth(next)(w, r)
			want := 204
			if !tc.allowed {
				want = 403
			}
			if tc.key == "hdk_revoked" {
				want = 401
			}
			if w.Code != want {
				t.Errorf("%s %s (%s) got %d want %d", method, path, tc.key, w.Code, want)
			}
		}
	}
	if len(spec.Paths) == 0 {
		t.Fatal("no paths")
	}
	for path, methods := range spec.Paths {
		for method := range methods {
			full := !strings.HasPrefix(path, "/api/admin/") && !strings.HasPrefix(path, "/api/auth/") && (!strings.HasPrefix(path, "/api/devices") || path == "/api/devices/current")
			read := method == "get" || method == "head" || method == "delete" && (path == "/api/devices/current" || path == "/api/push/devices/{device_id}")
			check(strings.ToUpper(method), path, full, full && read)
		}
	}
	for _, path := range []string{"/health", "/health/hourly", "/health/vitals", "/health/workouts", "/health/sleep/v2", "/health/checkpoint", "/api/future-write"} {
		check("POST", path, true, false)
		check("HEAD", path, true, true)
	}
	check("GET", "/auth/session", false, false)
	check("GET", "/mcp", false, false)
	r := httptest.NewRequest("DELETE", "/api/push/devices/"+uuid.NewString(), nil)
	r.Pattern = "DELETE /api/push/devices/{device_id}"
	r.SetPathValue("device_id", uuid.NewString())
	r.Header.Set("X-API-Key", "hdk_read")
	w := httptest.NewRecorder()
	m.IngestAuth(next)(w, r)
	if w.Code != 403 {
		t.Fatal("another push device was allowed")
	}
	if _, _, _, ok := m.DBForAPIKey(t.Context(), "hdk_full"); ok {
		t.Fatal("shared-key path accepted a device")
	}
	if _, _, admin, ok := m.DBForAPIKey(t.Context(), "shared"); !ok || !admin {
		t.Fatal("shared key lost admin privileges")
	}
}
