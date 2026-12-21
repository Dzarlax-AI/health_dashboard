package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"health-receiver/internal/accessauth"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
	"health-receiver/internal/testdb"
)

// This integration test uses only a database explicitly marked disposable by
// the HEALTH_DB_TESTS contract. It creates short-lived schemas and registry
// users, then removes those exact records during cleanup.
func TestCloudflareGuardUsesActiveRegistryTenantRoleAndAPIKey(t *testing.T) {
	dsn := testdb.DSN(t)
	registryDSN := os.Getenv("REGISTRY_TEST_DSN")
	if registryDSN == "" {
		registryDSN = dsn
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	checkPool, err := testdb.NewPool(ctx, registryDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	var disposable bool
	if err := checkPool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM health_test_metadata WHERE key='disposable_database' AND value='true')`).Scan(&disposable); err != nil || !disposable {
		t.Fatalf("Cloudflare auth integration requires disposable registry database marker (query error: %v)", err)
	}

	reg, err := registry.New(ctx, registryDSN)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.EnsureSchema(ctx); err != nil {
		reg.Close()
		t.Fatal(err)
	}
	db, err := testdb.NewPool(ctx, dsn, "")
	if err != nil {
		reg.Close()
		checkPool.Close()
		t.Fatal(err)
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	adminName, memberName := "cfadmin_"+suffix[len(suffix)-12:], "cfmember_"+suffix[len(suffix)-12:]
	adminSchema, memberSchema := "health_"+adminName, "health_"+memberName
	adminEmail, memberEmail := "cf-admin-"+suffix+"@example.test", "cf-member-"+suffix+"@example.test"
	for _, schema := range []string{adminSchema, memberSchema} {
		if err := testdb.CreateSchema(ctx, db, schema); err != nil {
			reg.Close()
			t.Fatal(err)
		}
	}
	var mgr *tenants.Manager
	t.Cleanup(func() {
		if mgr != nil {
			mgr.Close()
		}
		_, _ = checkPool.Exec(context.Background(), `DELETE FROM health_registry.users WHERE username = $1 OR username = $2`, adminName, memberName)
		_ = testdb.DropSchema(context.Background(), db, adminSchema)
		_ = testdb.DropSchema(context.Background(), db, memberSchema)
		reg.Close()
		db.Close()
		checkPool.Close()
	})
	admin, err := reg.CreateLegacyUser(ctx, registry.CreateUserReq{Username: adminName, SchemaName: adminSchema, Email: adminEmail, IsAdmin: true, InitialAPIKey: "api-" + suffix})
	if err != nil {
		t.Fatal(err)
	}
	member, err := reg.CreateLegacyUser(ctx, registry.CreateUserReq{Username: memberName, SchemaName: memberSchema, Email: memberEmail, IsAdmin: false, InitialAPIKey: "api-member-" + suffix})
	if err != nil {
		t.Fatal(err)
	}
	mgr = tenants.New(reg, dsn)
	adminDB, err := mgr.GetOrCreate(ctx, adminSchema)
	if err != nil {
		t.Fatal(err)
	}
	if err := adminDB.EnsureAuthSessionsTable(); err != nil {
		t.Fatal(err)
	}
	_, err = adminDB.CreateAuthSession(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	memberDB, err := mgr.GetOrCreate(ctx, memberSchema)
	if err != nil {
		t.Fatal(err)
	}
	if err := memberDB.EnsureAuthSessionsTable(); err != nil {
		t.Fatal(err)
	}
	oldSession, err := reg.CreateSession(ctx, adminName, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sessionSnapshot := func() string {
		t.Helper()
		var result string
		for _, schema := range []string{adminSchema, memberSchema} {
			var rows string
			query := "SELECT COALESCE(jsonb_agg(to_jsonb(s) ORDER BY id_hash)::text, '[]') FROM " + pgx.Identifier{schema, "auth_sessions"}.Sanitize() + " s"
			if err := db.QueryRow(ctx, query).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			result += rows
		}
		var registryRows string
		if err := checkPool.QueryRow(ctx, `SELECT COALESCE(jsonb_agg(to_jsonb(s) ORDER BY id_hash)::text, '[]') FROM health_registry.sessions s WHERE username=$1 OR username=$2`, adminName, memberName).Scan(&registryRows); err != nil {
			t.Fatal(err)
		}
		result += registryRows
		return result
	}
	beforeSessions := sessionSnapshot()
	h := New(mgr, reg, false)
	verifier := &fakeAccessVerifier{identities: map[string]*accessauth.Identity{
		"jwt-admin":  {Email: adminEmail, Username: adminName},
		"jwt-member": {Email: memberEmail, Username: memberName},
	}}
	h.ConfigureCloudflareAccess(verifier, "https://health.example.test")
	var sessionsBefore int64
	if err := checkPool.QueryRow(ctx, `SELECT count(*) FROM health_registry.sessions`).Scan(&sessionsBefore); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, token, key, username, schema string
		admin                              bool
	}{
		{"admin JWT", "jwt-admin", "", adminName, adminSchema, true},
		{"member JWT overrides spoofed selector", "jwt-member", "", memberName, memberSchema, false},
		{"member native key", "", member.APIKey, memberName, memberSchema, false},
		{"switch back to admin JWT", "jwt-admin", "", adminName, adminSchema, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
			r.AddCookie(&http.Cookie{Name: "auth", Value: oldSession})
			if tc.token != "" {
				r.Header.Set("Cf-Access-Jwt-Assertion", tc.token)
			}
			if tc.token == "jwt-member" {
				r.AddCookie(&http.Cookie{Name: "auth", Value: "alice-old-session"})
			}
			if tc.key != "" {
				r.Header.Set("X-API-Key", tc.key)
			}
			if tc.name == "member JWT overrides spoofed selector" {
				r.Header.Set("X-authentik-username", adminName)
				r.Header.Set("X-authentik-email", adminEmail)
			}
			w := httptest.NewRecorder()
			h.guard(func(w http.ResponseWriter, r *http.Request) {
				if got := ctxdb.SchemaFromContext(r.Context()); got != tc.schema {
					t.Errorf("tenant schema=%q want %q", got, tc.schema)
				}
				if got := ctxdb.IsAdminFromContext(r.Context()); got != tc.admin {
					t.Errorf("admin=%v want %v", got, tc.admin)
				}
				w.WriteHeader(http.StatusNoContent)
			}).ServeHTTP(w, r)
			if w.Code != http.StatusNoContent {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
			if len(w.Header().Values("Set-Cookie")) != 0 {
				t.Fatalf("unexpected local auth session: %v", w.Header().Values("Set-Cookie"))
			}
			if len(w.Header().Values("Set-Cookie")) != 0 {
				t.Fatal("Cloudflare request created a local session cookie")
			}
		})
	}
	t.Run("member cannot use admin handler", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/api/admin/users", nil)
		r.Header.Set("Cf-Access-Jwt-Assertion", "jwt-member")
		w := httptest.NewRecorder()
		h.adminGuard(func(http.ResponseWriter, *http.Request) { t.Fatal("member reached admin handler") }).ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("status=%d want 403", w.Code)
		}
	})
	t.Run("device sign-in", func(t *testing.T) {
		mux := http.NewServeMux()
		h.Register(mux)
		form := deviceForm()
		form.Set("username", adminName)
		form.Set("confirm", "yes")
		form.Set("redirect_uri", "https://other.example.test")
		r := httptest.NewRequest("POST", "/auth/device", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", h.accessOrigin)
		r.Header.Set("Cf-Access-Jwt-Assertion", "jwt-admin")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		callback, err := url.Parse(w.Header().Get("Location"))
		if w.Code != 303 || err != nil || callback.Scheme != "com.dzarlax.health-sync" || callback.Host != "auth" || callback.Query().Get("state") != form.Get("state") {
			t.Fatal("invalid callback", w.Code)
		}
		request := func(method, path, key, body string, want int) string {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			if key != "" {
				r.Header.Set("X-API-Key", key)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s status=%d want %d", method, path, w.Code, want)
			}
			return w.Body.String()
		}
		body, _ := json.Marshal(clientapi.DeviceTokenRequest{Code: callback.Query().Get("code"), Verifier: strings.Repeat("v", 43)})
		var token clientapi.DeviceTokenResponse
		if json.Unmarshal([]byte(request("POST", "/api/auth/token", "", string(body), 200)), &token) != nil || token.Username != adminName || token.Scope != "read" || token.DeviceID == "" {
			t.Fatal("wrong exchange response")
		}
		if request("POST", "/api/auth/token", "", string(body), 400) != request("POST", "/api/auth/token", "", "{}", 400) {
			t.Fatal("distinct exchange errors")
		}
		list := request("GET", "/api/devices", admin.APIKey, "", 200)
		if !strings.Contains(list, token.DeviceID) || strings.Contains(list, "hash") || strings.Contains(list, token.APIKey) {
			t.Fatal("unsafe device list")
		}
		for _, schemaDB := range []*storage.DB{adminDB, memberDB} {
			if err := schemaDB.MigrateSchemaContractContext(ctx); err != nil {
				t.Fatal(err)
			}
		}
		registration := storage.UpsertPushDeviceInput{
			DeviceID: uuid.MustParse(token.DeviceID), APNsToken: strings.Repeat("1", 64), APNsEnv: storage.PushEnvSandbox,
			BundleID: "test.health", Locale: "en", InboxContractVersion: storage.InboxContractV2,
		}
		if _, err := adminDB.UpsertPushDevice(ctx, registration); err != nil {
			t.Fatal(err)
		}
		if err := tenants.StopRevokedPushes(ctx, reg, mgr); err != nil {
			t.Fatal(err)
		}
		activePush := func(want int) {
			t.Helper()
			if n, err := adminDB.CountActivePushDevices(ctx, ""); err != nil || n != want {
				t.Fatalf("active push devices=%d want %d err=%v", n, want, err)
			}
		}
		request("DELETE", "/api/devices/"+token.DeviceID, member.APIKey, "", 204)
		activePush(1)
		before := verifier.calls
		verifier.err = accessauth.ErrUnavailable
		defer func() { verifier.err = nil }()
		if !strings.Contains(request("GET", "/api/session", token.APIKey, "", 200), `"is_admin":false`) {
			t.Fatal("inherited admin")
		}
		request("GET", "/api/admin/users", token.APIKey, "", 403)
		var own clientapi.NotificationSettingsResponse
		if json.Unmarshal([]byte(request("GET", "/api/settings", token.APIKey, "", 200)), &own) != nil || own.DeviceID != token.DeviceID {
			t.Fatalf("settings device_id=%q want %q", own.DeviceID, token.DeviceID)
		}
		if strings.Contains(request("GET", "/api/settings", admin.APIKey, "", 200), "device_id") {
			t.Fatal("shared key got a device id")
		}
		request("GET", "/api/settings?schema="+memberSchema, token.APIKey, "", 403)
		request("GET", "/api/devices", token.APIKey, "", 403)
		request("POST", "/api/settings", token.APIKey, "{}", 403)
		request("DELETE", "/api/devices/current", token.APIKey, "", 204)
		activePush(0)
		// A registration admitted before the revocation may land after it.
		if _, err := adminDB.UpsertPushDevice(ctx, registration); err != nil {
			t.Fatal(err)
		}
		activePush(1)
		if err := tenants.StopRevokedPushes(ctx, reg, mgr); err != nil {
			t.Fatal(err)
		}
		activePush(0)
		request("GET", "/api/session", token.APIKey, "", 401)
		if verifier.calls != before {
			t.Fatal("device depended on Access")
		}
	})
	var sessionsAfter int64
	if err := checkPool.QueryRow(ctx, `SELECT count(*) FROM health_registry.sessions`).Scan(&sessionsAfter); err != nil {
		t.Fatal(err)
	}
	if sessionsAfter != sessionsBefore {
		t.Fatalf("Cloudflare request changed registry session count: before=%d after=%d", sessionsBefore, sessionsAfter)
	}
	before := verifier.calls
	r := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
	r.Header.Set("X-API-Key", "invalid-"+suffix)
	r.Header.Set("Cf-Access-Jwt-Assertion", "jwt-admin")
	w := httptest.NewRecorder()
	h.guard(func(http.ResponseWriter, *http.Request) { t.Fatal("invalid key fell through to valid JWT") }).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || verifier.calls != before {
		t.Fatalf("status=%d verifier calls=%d want %d", w.Code, verifier.calls, before)
	}

	// Verify that the configured usernames still refer to active registry rows.
	if _, err := reg.GetByUsername(ctx, admin.Username); err != nil {
		t.Fatalf("admin registry row not active: %v", err)
	}
	if _, err := checkPool.Exec(ctx, `UPDATE health_registry.users SET provisioning_state='failed' WHERE username=$1`, memberName); err != nil {
		t.Fatal(err)
	}
	for _, useKey := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/api/dashboard", nil)
		if useKey {
			r.Header.Set("X-API-Key", member.APIKey)
		} else {
			r.Header.Set("Cf-Access-Jwt-Assertion", "jwt-member")
		}
		w := httptest.NewRecorder()
		h.guard(func(http.ResponseWriter, *http.Request) { t.Fatal("inactive user authorized") }).ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("inactive user key=%v status=%d", useKey, w.Code)
		}
	}
	if got := sessionSnapshot(); got != beforeSessions {
		t.Fatal("Cloudflare authentication mutated local session rows")
	}
}
