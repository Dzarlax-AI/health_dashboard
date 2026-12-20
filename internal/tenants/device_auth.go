package tenants

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/registry"
)

type deviceContextKey struct{}

func RequestDevice(r *http.Request) (registry.DeviceAccess, bool) {
	d, ok := r.Context().Value(deviceContextKey{}).(registry.DeviceAccess)
	return d, ok
}

func deviceAllowed(r *http.Request, d registry.DeviceAccess) bool {
	if d.Scope != "full" && d.Scope != "read" {
		return false
	}
	path := r.URL.Path
	switch {
	case r.Method == http.MethodDelete && path == "/api/devices/current":
		return true
	case r.Method == http.MethodDelete && r.Pattern == "DELETE /api/push/devices/{device_id}":
		id, err := uuid.Parse(r.PathValue("device_id"))
		return err == nil && id == d.ID
	case path == "/api/admin" || strings.HasPrefix(path, "/api/admin/"),
		path == "/api/devices" || strings.HasPrefix(path, "/api/devices/"),
		strings.HasPrefix(path, "/api/auth/"):
		return false
	case strings.HasPrefix(path, "/api/"), path == "/health", path == "/health/hourly",
		path == "/health/vitals", path == "/health/workouts", path == "/health/sleep/v2", path == "/health/checkpoint":
		return d.Scope == "full" || r.Method == http.MethodGet || r.Method == http.MethodHead
	}
	return false
}

// DeviceGuard runs before ambient browser credentials so a rejected key
// cannot fall back to a session or inherit the profile's admin privileges.
func (m *Manager) DeviceGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		keys := r.Header.Values("X-API-Key")
		for _, key := range keys {
			if !registry.IsDeviceKey(key) {
				continue
			}
			if len(keys) != 1 || m == nil || m.LegacyMode() || m.reg == nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			d, err := m.reg.GetDeviceKey(r.Context(), key)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !deviceAllowed(r, d) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			db, err := m.GetOrCreate(r.Context(), d.Schema)
			if err != nil || db == nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			ctx := ctxdb.WithDB(r.Context(), db, d.Schema)
			ctx = ctxdb.WithIsAdmin(ctx, false)
			next(w, r.WithContext(context.WithValue(ctx, deviceContextKey{}, d)))
			return
		}
		next(w, r)
	}
}

func (m *Manager) IngestAuth(next http.HandlerFunc) http.HandlerFunc {
	return m.DeviceGuard(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := RequestDevice(r); ok {
			next(w, r)
			return
		}
		db, schema, _, ok := m.DBForAPIKey(r.Context(), r.Header.Get("X-API-Key"))
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r.WithContext(ctxdb.WithDB(r.Context(), db, schema)))
	})
}

// StopRevokedPushes disables the push registrations of every revoked device. The
// registry and the profile cannot change in one transaction, and a registration
// admitted just before the revocation may land after it, so this runs repeatedly.
func StopRevokedPushes(ctx context.Context, reg *registry.Registry, m *Manager) error {
	revoked, err := reg.RevokedDevices(ctx)
	if err != nil {
		return err
	}
	var failed []error
	for schema, ids := range revoked {
		db, err := m.GetOrCreate(ctx, schema)
		if err == nil {
			err = db.DisablePushDevices(ctx, ids...)
		}
		if err != nil {
			failed = append(failed, fmt.Errorf("stop revoked pushes: %w", err))
		}
	}
	return errors.Join(failed...)
}
