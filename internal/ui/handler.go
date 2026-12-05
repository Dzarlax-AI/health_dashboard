package ui

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"health-receiver/internal/accessauth"
	"health-receiver/internal/ai"
	clientapi "health-receiver/internal/api"
	"health-receiver/internal/apnspush"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/health"
	"health-receiver/internal/metriccontract"
	"health-receiver/internal/notify"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

const (
	authCookieName = "auth"
	authSessionTTL = 30 * 24 * time.Hour
)

type Handler struct {
	mgr                *tenants.Manager
	reg                *registry.Registry
	trustFwdAuth       bool
	trustedFwdAuthNets []*net.IPNet
	accessVerifier     interface {
		Verify(context.Context, string) (*accessauth.Identity, error)
	}
	accessOrigin         string
	accessAPIKeyResolver func(context.Context, string) (*storage.DB, string, bool, bool)
	accessUserResolver   func(context.Context, string) (*storage.DB, string, bool, bool)
	setupToken           string
	ipLimiter            *attemptLimiter
	accountLimiter       *attemptLimiter
	onTenantCreated      func(schema string)
	tenantSetup          tenants.TenantSetup
	setupReconcileMu     sync.Mutex
	setupReconcileLast   time.Time
	setupReconciling     bool

	// Webhook integration (optional). When configured, settings POST
	// paths that change Telegram config trigger an async registrar
	// call to setWebhook/deleteWebhook and persist a status badge.
	// Nil registrar disables the side effect entirely — the settings
	// save still succeeds, just no Telegram-side update.
	webhookRegistrar  notify.WebhookRegistrar
	webhookBaseURL    string
	onCheckinAnswered func(db *storage.DB, schema string)
	apnsTransport     *apnspush.TransportConfig
}

func New(mgr *tenants.Manager, reg *registry.Registry, trustFwdAuth bool) *Handler {
	return &Handler{mgr: mgr, reg: reg, trustFwdAuth: trustFwdAuth, ipLimiter: newAttemptLimiter(5, 15*time.Minute, 10000), accountLimiter: newAttemptLimiter(5, 15*time.Minute, 10000)}
}
func (h *Handler) SetSetupToken(s string)               { h.setupToken = s }
func (h *Handler) SetTenantSetup(s tenants.TenantSetup) { h.tenantSetup = s }

// ConfigureCloudflareAccess enables the opt-in browser auth profile. The API
// key resolver remains independent and is evaluated before any JWT lookup.
func (h *Handler) ConfigureCloudflareAccess(verifier interface {
	Verify(context.Context, string) (*accessauth.Identity, error)
}, origin string) {
	h.accessVerifier = verifier
	h.accessOrigin = origin
}

// ConfigureWebhook plugs the Telegram webhook registrar into the
// settings write path. Called once at server boot from main.go with
// the production registrar + base URL. Idempotent — overwrites any
// previous registration. Leaving this uncalled keeps the side effect
// disabled (legacy behaviour: settings save without Telegram-side
// re-registration).
func (h *Handler) ConfigureWebhook(registrar notify.WebhookRegistrar, baseURL string) {
	h.webhookRegistrar = registrar
	h.webhookBaseURL = baseURL
}

// OnTenantCreated registers a callback invoked after a new user schema is provisioned.
// Called from the setup wizard. Can be used to start per-tenant schedulers.
func (h *Handler) OnTenantCreated(fn func(schema string)) {
	h.onTenantCreated = fn
}

func (h *Handler) ConfigureCheckinRefresh(fn func(db *storage.DB, schema string)) {
	h.onCheckinAnswered = fn
}

// adminGuard wraps guard() and additionally requires is_admin.
func (h *Handler) adminGuard(next http.HandlerFunc) http.HandlerFunc {
	return h.guard(func(w http.ResponseWriter, r *http.Request) {
		if !ctxdb.IsAdminFromContext(r.Context()) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	})
}

// isAdmin reports whether the current request user is an admin.
func (h *Handler) isAdmin(r *http.Request) bool {
	if h.mgr.LegacyMode() {
		return true
	}
	return ctxdb.IsAdminFromContext(r.Context())
}

func (h *Handler) setAuthCookie(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.authCookieSecure(r),
		MaxAge:   int(authSessionTTL.Seconds()),
	})
}

func (h *Handler) expireAuthCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     authCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   h.authCookieSecure(r),
		MaxAge:   -1,
	})
}

func (h *Handler) authCookieSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !h.trustedProxy(r) {
		return false
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// basePage builds a BasePage populated with lang, title, nav and isAdmin.
func (h *Handler) basePage(r *http.Request, title, activeNav string) BasePage {
	return BasePage{
		Lang:      langFromRequest(r),
		Title:     title,
		ActiveNav: activeNav,
		IsAdmin:   h.isAdmin(r),
		StaticVer: StaticVer(),
	}
}

func (h *Handler) Register(mux *http.ServeMux) {
	// Auth
	mux.HandleFunc("/login", h.login)
	mux.HandleFunc("GET /auth/session", h.guard(h.sessionRecovery))
	mux.HandleFunc("POST /logout", h.logout)
	mux.HandleFunc("/setup", h.setup)
	mux.HandleFunc("/_internal/cloudflare-access/verify", h.cloudflareAccessVerify)

	// Page routes
	mux.HandleFunc("GET /{$}", h.guard(h.pageDashboard))
	mux.HandleFunc("GET /sleep", h.guard(h.pageSleep))
	mux.HandleFunc("GET /cardio", h.guard(h.pageCardio))
	mux.HandleFunc("GET /activity", h.guard(h.pageActivity))
	mux.HandleFunc("GET /recovery", h.guard(h.pageRecovery))
	mux.HandleFunc("GET /metrics", h.guard(h.pageMetrics))
	mux.HandleFunc("GET /metrics/{name}", h.guard(h.pageMetricDetail))
	mux.HandleFunc("GET /settings", h.guard(h.pageSettings))
	mux.HandleFunc("GET /admin", h.adminGuard(h.pageAdmin))

	// htmx fragments
	mux.HandleFunc("GET /fragments/metrics-list", h.guard(h.fragmentMetricsList))
	mux.HandleFunc("GET /fragments/step-daily-series", h.guard(h.stepDailySeries))
	mux.HandleFunc("GET /fragments/admin-status", h.adminGuard(h.fragmentAdminStatus))
	mux.HandleFunc("GET /fragments/admin-readiness-contract", h.adminGuard(h.fragmentAdminReadinessContract))
	mux.HandleFunc("GET /fragments/admin-readiness-monitoring", h.adminGuard(h.fragmentAdminReadinessMonitoring))
	mux.HandleFunc("GET /fragments/admin-readiness-onboarding/step-1", h.adminGuard(h.fragmentOnboardingStep1))
	mux.HandleFunc("GET /fragments/admin-readiness-onboarding/step-2", h.adminGuard(h.fragmentOnboardingStep2))
	mux.HandleFunc("GET /fragments/admin-readiness-onboarding/step-3", h.adminGuard(h.fragmentOnboardingStep3))
	mux.HandleFunc("GET /fragments/admin-readiness-onboarding/step-4-plan", h.adminGuard(h.fragmentOnboardingStep4Plan))
	mux.HandleFunc("POST /fragments/admin-readiness-onboarding/step-4-run", h.adminGuard(h.fragmentOnboardingStep4Run))
	mux.HandleFunc("GET /fragments/admin-readiness-onboarding/step-5", h.adminGuard(h.fragmentOnboardingStep5))
	mux.HandleFunc("POST /fragments/admin-readiness-onboarding/step-6-run", h.adminGuard(h.fragmentOnboardingStep6Run))
	mux.HandleFunc("GET /fragments/admin-readiness-onboarding/step-7", h.adminGuard(h.fragmentOnboardingStep7))

	// Static assets
	mux.HandleFunc("GET /static/", serveStatic)

	// JSON API — available to all authenticated users
	mux.HandleFunc("/health/checkpoint", h.guard(h.syncCheckpoint))
	mux.HandleFunc("/api/metrics", h.guard(h.listMetrics))
	mux.HandleFunc("/api/metrics/latest", h.guard(h.latestMetricValues))
	mux.HandleFunc("/api/metrics/range", h.guard(h.metricRange))
	mux.HandleFunc("/api/metrics/data", h.guard(h.metricData))
	mux.HandleFunc("GET /api/derived-metrics", h.guard(h.derivedMetrics))
	mux.HandleFunc("GET /api/explanations/{key}", h.guard(h.explanation))
	mux.HandleFunc("GET /api/sleep/comparison", h.guard(h.sleepDurationComparison))
	mux.HandleFunc("GET /api/sleep/balance", h.guard(h.sleepDurationBalance))
	mux.HandleFunc("GET /api/sleep/nights", h.guard(h.sleepNights))
	mux.HandleFunc("GET /api/sleep/goal", h.guard(h.sleepGoal))
	mux.HandleFunc("PUT /api/sleep/goal", h.guard(h.sleepGoal))
	mux.HandleFunc("/api/dashboard", h.guard(h.dashboard))
	mux.HandleFunc("/api/health-briefing", h.guard(h.healthBriefing))
	mux.HandleFunc("/api/ai-briefing", h.guard(h.aiBriefing))
	mux.HandleFunc("GET /api/reports/history", h.guard(h.reportHistoryList))
	mux.HandleFunc("GET /api/reports/history/{id}", h.guard(h.reportHistoryDetail))
	mux.HandleFunc("GET /api/inbox", h.guard(h.inboxList))
	mux.HandleFunc("GET /api/inbox/pending", h.guard(h.inboxPending))
	mux.HandleFunc("POST /api/inbox/read-all", h.guard(h.inboxReadAll))
	mux.HandleFunc("GET /api/inbox/{id}", h.guard(h.inboxDetail))
	mux.HandleFunc("POST /api/inbox/{id}/read", h.guard(h.inboxMarkRead))
	mux.HandleFunc("POST /api/prompts/{prompt_id}/answer", h.guard(h.promptAnswer))
	mux.HandleFunc("GET /api/notifications/preferences", h.guard(h.notificationPreferencesGet))
	mux.HandleFunc("PUT /api/notifications/preferences", h.guard(h.notificationPreferencesPut))
	mux.HandleFunc("POST /api/push/devices", h.guard(h.pushDeviceRegister))
	mux.HandleFunc("DELETE /api/push/devices/{device_id}", h.guard(h.pushDeviceDelete))
	mux.HandleFunc("GET /api/today-insights", h.guard(h.todayInsights))
	mux.HandleFunc("GET /api/section/{key}", h.guard(h.sectionAPI))
	mux.HandleFunc("GET /api/sections", h.guard(h.sectionsCatalogue))
	mux.HandleFunc("/api/readiness-history", h.guard(h.readinessHistory))
	mux.HandleFunc("/api/energy-history", h.guard(h.energyHistory))
	mux.HandleFunc("GET /api/session", h.guard(h.clientSession))
	mux.HandleFunc("/api/settings", h.guard(h.userSettings))
	mux.HandleFunc("/api/settings/test-notify", h.guard(h.adminTestNotify))
	mux.HandleFunc("/api/import/upload", h.guard(h.adminImportUpload))
	mux.HandleFunc("/api/import/status", h.guard(h.adminImportStatus))

	// JSON API — admin only
	mux.HandleFunc("/api/admin/status", h.adminGuard(h.adminStatus))
	mux.HandleFunc("/api/admin/backfill", h.adminGuard(h.adminBackfill))
	mux.HandleFunc("/api/webhook-status", h.guard(h.webhookStatus))
	mux.HandleFunc("/api/webhook-status/retry", h.adminGuard(h.webhookStatusRetry))
	mux.HandleFunc("/api/admin/readiness-redesign/backfill", h.adminGuard(h.adminReadinessRedesignBackfill))
	mux.HandleFunc("/api/admin/readiness-redesign/config", h.adminGuard(h.adminReadinessRedesignConfig))
	mux.HandleFunc("/api/admin/readiness-redesign/operational-contract", h.adminGuard(h.adminReadinessRedesignOperationalContract))
	mux.HandleFunc("/api/admin/readiness-redesign/chip-calibrations", h.adminGuard(h.adminReadinessRedesignChipCalibrations))
	mux.HandleFunc("/api/admin/readiness-redesign/monitoring", h.adminGuard(h.adminReadinessRedesignMonitoring))
	mux.HandleFunc("/api/admin/gaps", h.adminGuard(h.adminGaps))
	mux.HandleFunc("/api/admin/quality-audit", h.adminGuard(h.adminQualityAudit))
	mux.HandleFunc("/api/admin/quality-fix", h.adminGuard(h.adminQualityFix))
	mux.HandleFunc("/api/admin/quality-digest", h.adminGuard(h.adminQualityDigest))
	mux.HandleFunc("/api/admin/checkin-coverage", h.adminGuard(h.adminCheckinCoverage))
	mux.HandleFunc("/api/admin/settings", h.adminGuard(h.adminAISettings))
	mux.HandleFunc("/api/admin/today-insights/config", h.adminGuard(h.adminTodayInsightsConfig))
	mux.HandleFunc("/api/admin/today-insights/b1-quality-gate", h.adminGuard(h.adminTodayInsightsB1QualityGate))
	mux.HandleFunc("/api/admin/ai-models", h.adminGuard(h.adminAIModels))
	mux.HandleFunc("/api/admin/energy-settings", h.adminGuard(h.adminEnergySettings))
	mux.HandleFunc("/api/admin/stress-observability", h.adminGuard(h.adminStressObservability))
	mux.HandleFunc("/api/admin/stress-validation", h.adminGuard(h.adminStressValidation))
	mux.HandleFunc("GET /api/admin/users/{username}/api-key", h.adminGuard(h.adminUserAPIKey))
	mux.HandleFunc("/api/admin/users", h.adminGuard(h.adminUsers))
	h.registerEnergyBackfillRoutes(mux)
}

// tenantDB returns the tenant DB stored in the request context by guard().
func (h *Handler) tenantDB(r *http.Request) *storage.DB {
	return ctxdb.FromContext(r.Context())
}

// tenantSchema returns the tenant schema name from the request context.
func (h *Handler) tenantSchema(r *http.Request) string {
	return ctxdb.SchemaFromContext(r.Context())
}

type adminTenantScope struct {
	DB       *storage.DB
	Schema   string
	Username string
}

type adminTenantSchemaScope struct {
	Schema   string
	Username string
}

type httpStatusError struct {
	status int
	msg    string
}

func (e httpStatusError) Error() string { return e.msg }

// resolveAdminTenantScope returns the request tenant by default, or an
// admin-selected schema= override after validating it against the registry.
func (h *Handler) resolveAdminTenantScope(r *http.Request) (adminTenantScope, *httpStatusError) {
	db := h.tenantDB(r)
	schema := h.tenantSchema(r)
	if db == nil || schema == "" {
		return adminTenantScope{}, &httpStatusError{status: http.StatusServiceUnavailable, msg: "tenant DB unavailable"}
	}

	schemaScope, scopeErr := h.resolveAdminTenantSchemaScope(r)
	if scopeErr != nil {
		return adminTenantScope{}, scopeErr
	}
	if schemaScope.Schema == schema {
		return adminTenantScope{DB: db, Schema: schema, Username: schemaScope.Username}, nil
	}

	targetDB, err := h.mgr.GetOrCreate(r.Context(), schemaScope.Schema)
	if err != nil || targetDB == nil {
		return adminTenantScope{}, &httpStatusError{status: http.StatusServiceUnavailable, msg: "tenant DB pool not initialised"}
	}
	return adminTenantScope{DB: targetDB, Schema: schemaScope.Schema, Username: schemaScope.Username}, nil
}

// resolveAdminTenantSchemaScope validates the request tenant or admin-selected
// schema= override without opening the tenant DB. Use this for in-memory or
// registry-only status endpoints that must remain visible during tenant outages.
func (h *Handler) resolveAdminTenantSchemaScope(r *http.Request) (adminTenantSchemaScope, *httpStatusError) {
	schema := h.tenantSchema(r)
	if schema == "" {
		return adminTenantSchemaScope{}, &httpStatusError{status: http.StatusServiceUnavailable, msg: "tenant schema unavailable"}
	}

	target := strings.TrimSpace(r.URL.Query().Get("schema"))
	if target == "" || target == schema {
		username := ""
		if h.reg != nil && !h.mgr.LegacyMode() {
			if u, err := h.reg.GetBySchema(r.Context(), schema); err == nil && u != nil {
				username = u.Username
			}
		}
		return adminTenantSchemaScope{Schema: schema, Username: username}, nil
	}

	if !ctxdb.IsAdminFromContext(r.Context()) {
		return adminTenantSchemaScope{}, &httpStatusError{status: http.StatusForbidden, msg: "forbidden"}
	}

	if h.reg == nil {
		return adminTenantSchemaScope{}, &httpStatusError{status: http.StatusServiceUnavailable, msg: "registry not available"}
	}

	user, err := h.reg.GetBySchema(r.Context(), target)
	if errors.Is(err, registry.ErrUserNotFound) {
		return adminTenantSchemaScope{}, &httpStatusError{status: http.StatusBadRequest, msg: "unknown schema"}
	}
	if err != nil {
		return adminTenantSchemaScope{}, &httpStatusError{status: http.StatusServiceUnavailable, msg: "registry lookup failed"}
	}
	if user == nil {
		return adminTenantSchemaScope{}, &httpStatusError{status: http.StatusBadRequest, msg: "unknown schema"}
	}
	return adminTenantSchemaScope{Schema: user.SchemaName, Username: user.Username}, nil
}

func writeStatusError(w http.ResponseWriter, err *httpStatusError) {
	if err == nil {
		return
	}
	http.Error(w, err.msg, err.status)
}

// guard resolves the tenant from the session and injects the DB into the context.
func (h *Handler) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.accessVerifier != nil {
			h.cloudflareGuard(next, w, r)
			return
		}
		// Legacy single-user mode: use env-var credentials.
		if h.mgr.LegacyMode() {
			db := h.mgr.LegacyDB()
			inject := func() {
				ctx := ctxdb.WithDB(r.Context(), db, "health")
				ctx = ctxdb.WithIsAdmin(ctx, true)
				next(w, r.WithContext(ctx))
			}

			// Authentik forward auth
			if h.forwardAuthIdentityTrusted(r) &&
				(r.Header.Get("X-authentik-username") != "" || r.Header.Get("X-authentik-email") != "") {
				// Issue a local cookie so requests survive Authentik session expiry.
				if cookie, err := r.Cookie(authCookieName); err != nil || !db.AuthSessionValid(cookie.Value) {
					if token, err := db.CreateAuthSession(authSessionTTL); err == nil {
						h.setAuthCookie(w, r, token)
					}
				}
				inject()
				return
			}
			// API key
			if key := r.Header.Get("X-API-Key"); key != "" {
				if subtle.ConstantTimeCompare([]byte(key), []byte(h.mgr.LegacyAPIKey())) == 1 {
					inject()
					return
				}
			}
			// Cookie
			if cookie, err := r.Cookie(authCookieName); err == nil && db.AuthSessionValid(cookie.Value) {
				inject()
				return
			}
			h.rejectUnauthenticated(w, r)
			return
		}

		// Multi-user mode.

		// New install: redirect to setup wizard before anything else.
		if h.reg != nil && h.reg.IsEmpty(r.Context()) {
			if isAPIRequest(r) {
				writeAPIAuthenticationRequired(w)
				return
			}
			http.Redirect(w, r, "/setup", http.StatusFound)
			return
		}

		inject := func(db *storage.DB, schema string, isAdmin bool) {
			ctx := ctxdb.WithDB(r.Context(), db, schema)
			ctx = ctxdb.WithIsAdmin(ctx, isAdmin)
			next(w, r.WithContext(ctx))
		}

		// issueForwardAuthSession issues a local session cookie so the user stays logged in
		// even if the Authentik session expires between requests.
		issueForwardAuthSession := func(username string) {
			if cookie, err := r.Cookie(authCookieName); err == nil {
				if u, err := h.reg.GetSessionUser(r.Context(), cookie.Value); err == nil && u.Username == username {
					return
				}
			}
			if token, err := h.reg.CreateSession(r.Context(), username, authSessionTTL); err == nil {
				h.setAuthCookie(w, r, token)
			}
		}

		// Authentik forward auth: trust X-authentik-username / X-authentik-email headers.
		if h.forwardAuthIdentityTrusted(r) {
			authentikUser := r.Header.Get("X-authentik-username")
			authentikEmail := r.Header.Get("X-authentik-email")
			if authentikUser != "" || authentikEmail != "" {
				if authentikUser != "" {
					if db, schema, isAdmin, ok := h.mgr.DBForUsername(r.Context(), authentikUser); ok {
						issueForwardAuthSession(authentikUser)
						inject(db, schema, isAdmin)
						return
					}
				}
				if authentikEmail != "" {
					if db, schema, isAdmin, ok := h.mgr.DBForEmail(r.Context(), authentikEmail); ok {
						if u, err := h.reg.GetByEmail(r.Context(), authentikEmail); err == nil {
							issueForwardAuthSession(u.Username)
						}
						inject(db, schema, isAdmin)
						return
					}
				}
			}
		}

		// API key (for /health/checkpoint called from iOS app).
		if key := r.Header.Get("X-API-Key"); key != "" {
			if db, schema, isAdmin, ok := h.mgr.DBForAPIKey(r.Context(), key); ok {
				inject(db, schema, isAdmin)
				return
			}
		}

		// Session cookie: opaque random token, backed by health_registry.sessions.
		if cookie, err := r.Cookie(authCookieName); err == nil {
			if user, err := h.reg.GetSessionUser(r.Context(), cookie.Value); err == nil {
				if db, schema, isAdmin, ok := h.mgr.DBForUsername(r.Context(), user.Username); ok {
					inject(db, schema, isAdmin)
					return
				}
			}
		}

		h.rejectUnauthenticated(w, r)
	}
}

func (h *Handler) cloudflareGuard(next http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	apiKeys := r.Header.Values("X-API-Key")
	if len(apiKeys) > 1 {
		writeAPIAuthenticationRequired(w)
		return
	}
	if len(apiKeys) == 1 {
		key := apiKeys[0]
		var db *storage.DB
		var schema string
		var admin, ok bool
		if h.mgr != nil && h.mgr.LegacyMode() {
			if key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(h.mgr.LegacyAPIKey())) == 1 {
				db, schema, admin, ok = h.mgr.LegacyDB(), "health", true, true
			}
		} else if key != "" {
			db, schema, admin, ok = h.resolveAccessAPIKey(r.Context(), key)
		}
		if !ok || db == nil {
			writeAPIAuthenticationRequired(w)
			return
		}
		ctx := ctxdb.WithDB(r.Context(), db, schema)
		ctx = ctxdb.WithIsAdmin(ctx, admin)
		next(w, r.WithContext(ctx))
		return
	}
	identity, err := h.cloudflareIdentity(r)
	if err != nil || identity == nil {
		if errors.Is(err, accessauth.ErrUnavailable) {
			http.Error(w, "authentication temporarily unavailable", http.StatusServiceUnavailable)
			return
		}
		h.rejectCloudflareUnauthenticated(w, r)
		return
	}
	if unsafeMethod(r.Method) && !h.sameOrigin(r) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	db, schema, admin, ok := h.resolveAccessUsername(r.Context(), identity.Username)
	if !ok || db == nil {
		h.rejectCloudflareUnauthenticated(w, r)
		return
	}
	ctx := ctxdb.WithDB(r.Context(), db, schema)
	ctx = ctxdb.WithIsAdmin(ctx, admin)
	next(w, r.WithContext(ctx))
}

func (h *Handler) cloudflareIdentity(r *http.Request) (*accessauth.Identity, error) {
	headers := r.Header.Values("Cf-Access-Jwt-Assertion")
	var headerToken string
	if len(headers) > 1 {
		return nil, errors.New("duplicate access assertion")
	}
	headerPresent := len(headers) == 1
	if headerPresent {
		headerToken = headers[0]
	}
	var cookieTokens []string
	cookiePresent := false
	for _, c := range r.Cookies() {
		if c.Name == "CF_Authorization" {
			cookiePresent = true
			cookieTokens = append(cookieTokens, c.Value)
		}
	}
	if len(cookieTokens) > 1 {
		return nil, errors.New("duplicate access cookies")
	}
	cookieToken := ""
	if len(cookieTokens) == 1 {
		cookieToken = cookieTokens[0]
	}
	if headerPresent && headerToken == "" {
		return nil, errors.New("empty access assertion")
	}
	if cookiePresent && cookieToken == "" {
		return nil, errors.New("empty access cookie")
	}
	if headerToken != "" && cookieToken != "" && headerToken != cookieToken {
		return nil, errors.New("conflicting access assertions")
	}
	token := headerToken
	if token == "" {
		token = cookieToken
	}
	if token == "" {
		return nil, errors.New("missing access assertion")
	}
	return h.accessVerifier.Verify(r.Context(), token)
}

func (h *Handler) cloudflareAccessVerify(w http.ResponseWriter, r *http.Request) {
	if h.accessVerifier == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	identity, err := h.cloudflareIdentity(r)
	if errors.Is(err, accessauth.ErrUnavailable) {
		http.Error(w, "authentication temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil || identity == nil || (h.mgr != nil && h.mgr.LegacyMode()) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if _, _, _, ok := h.resolveAccessUsername(r.Context(), identity.Username); !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) resolveAccessAPIKey(ctx context.Context, key string) (*storage.DB, string, bool, bool) {
	if h.accessAPIKeyResolver != nil {
		return h.accessAPIKeyResolver(ctx, key)
	}
	if h.mgr == nil {
		return nil, "", false, false
	}
	return h.mgr.DBForAPIKey(ctx, key)
}

func (h *Handler) resolveAccessUsername(ctx context.Context, username string) (*storage.DB, string, bool, bool) {
	if h.accessUserResolver != nil {
		return h.accessUserResolver(ctx, username)
	}
	if h.mgr == nil || h.mgr.LegacyMode() {
		return nil, "", false, false
	}
	return h.mgr.DBForUsername(ctx, username)
}

func (h *Handler) rejectCloudflareUnauthenticated(w http.ResponseWriter, r *http.Request) {
	if isAPIRequest(r) || r.URL.Path == "/auth/session" || r.URL.Path == "/_internal/cloudflare-access/verify" {
		writeAPIAuthenticationRequired(w)
		return
	}
	http.Redirect(w, r, "/login?next="+r.URL.RequestURI(), http.StatusFound)
}

func unsafeMethod(method string) bool {
	return method != http.MethodGet && method != http.MethodHead && method != http.MethodOptions
}

func (h *Handler) sameOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] != "null" && origins[0] == h.accessOrigin
}

func isAPIRequest(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path, "/api/")
}

// forwardAuthIdentityTrusted accepts Authentik identity only on protected
// document requests. API and machine routers deliberately bypass ForwardAuth;
// never treat client-supplied X-authentik-* headers as their credentials.
func (h *Handler) forwardAuthIdentityTrusted(r *http.Request) bool {
	return !isAPIRequest(r) && !strings.HasPrefix(r.URL.Path, "/health") && h.forwardAuthTrusted(r)
}

func writeAPIAuthenticationRequired(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"authentication required"}`))
}

func (h *Handler) rejectUnauthenticated(w http.ResponseWriter, r *http.Request) {
	if isAPIRequest(r) {
		writeAPIAuthenticationRequired(w)
		return
	}
	http.Redirect(w, r, "/login?next="+r.URL.RequestURI(), http.StatusFound)
}

// sessionRecovery runs behind the Authentik-protected document router. guard
// refreshes the opaque local session from trusted ForwardAuth headers before
// this handler returns the browser to its original SPA route.
func (h *Handler) sessionRecovery(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, safeNext(r.URL.Query().Get("next")), http.StatusFound)
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	if h.accessVerifier != nil {
		if r.Method != http.MethodGet {
			http.Error(w, "password login is disabled", http.StatusForbidden)
			return
		}
		http.Redirect(w, r, "/auth/session?next="+url.QueryEscape(safeNext(r.URL.Query().Get("next"))), http.StatusFound)
		return
	}
	// If no users exist yet, redirect to setup wizard.
	if !h.mgr.LegacyMode() && h.reg != nil && h.reg.IsEmpty(r.Context()) {
		http.Redirect(w, r, "/setup", http.StatusFound)
		return
	}

	next := safeNext(r.URL.Query().Get("next"))

	if r.Method == http.MethodPost {
		password := r.FormValue("password")
		if !h.allowLoginIP(w, r) {
			return
		}

		// Legacy mode: compare against env password hash directly.
		if h.mgr.LegacyMode() {
			if !h.allowLoginAccount(w, "legacy") {
				return
			}
			if ok, _ := registry.VerifyPassword(h.mgr.LegacyPasswordHash(), password); ok {
				token, err := h.mgr.LegacyDB().CreateAuthSession(authSessionTTL)
				if err != nil {
					http.Error(w, "create session", http.StatusServiceUnavailable)
					return
				}
				h.setAuthCookie(w, r, token)
				h.clearLoginLimits(r, "legacy")
				http.Redirect(w, r, next, http.StatusFound)
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			renderPage(w, "login", loginPageData{Error: "Invalid password.", MultiUser: false})
			return
		}

		// Multi-user mode: require username.
		username := r.FormValue("username")
		user, err := h.reg.GetByUsername(r.Context(), username)
		if err != nil {
			if !h.allowLoginAccount(w, "unknown") {
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
			renderPage(w, "login", loginPageData{Error: "Invalid username or password.", MultiUser: true})
			return
		}
		if !h.allowLoginAccount(w, user.Username) {
			return
		}
		ok, needsRehash := registry.VerifyPassword(user.PasswordHash, password)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			renderPage(w, "login", loginPageData{Error: "Invalid username or password.", MultiUser: true})
			return
		}
		if needsRehash {
			if newHash, err := registry.HashPasswordForStorage(password); err == nil {
				_ = h.reg.UpdatePasswordHash(r.Context(), user.Username, newHash)
			}
		}
		token, err := h.reg.CreateSession(r.Context(), user.Username, authSessionTTL)
		if err != nil {
			http.Error(w, "create session", http.StatusServiceUnavailable)
			return
		}
		h.setAuthCookie(w, r, token)
		h.clearLoginLimits(r, user.Username)
		http.Redirect(w, r, next, http.StatusFound)
		return
	}

	renderPage(w, "login", loginPageData{MultiUser: !h.mgr.LegacyMode()})
}

func (h *Handler) logout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if h.accessVerifier != nil {
		identity, err := h.cloudflareIdentity(r)
		if err != nil || identity == nil {
			if errors.Is(err, accessauth.ErrUnavailable) {
				http.Error(w, "authentication temporarily unavailable", http.StatusServiceUnavailable)
			} else {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
			return
		}
		if !h.sameOrigin(r) {
			http.Error(w, "same-origin request required", http.StatusForbidden)
			return
		}
		if h.mgr != nil && h.mgr.LegacyMode() {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if _, _, _, ok := h.resolveAccessUsername(r.Context(), identity.Username); !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, "/cdn-cgi/access/logout", http.StatusSeeOther)
		return
	}
	if cookie, err := r.Cookie(authCookieName); err == nil {
		if h.mgr.LegacyMode() {
			_ = h.mgr.LegacyDB().DeleteAuthSession(cookie.Value)
		} else if h.reg != nil {
			_ = h.reg.DeleteSession(r.Context(), cookie.Value)
		}
	}
	h.expireAuthCookie(w, r)
	http.Redirect(w, r, "/login", http.StatusFound)
}

type loginPageData struct {
	Error     string
	MultiUser bool
}

func setupAvailable(legacyMode, registryPresent, registryEmpty bool) bool {
	return !legacyMode && registryPresent && registryEmpty
}

func (h *Handler) setup(w http.ResponseWriter, r *http.Request) {
	if h.accessVerifier != nil {
		if r.Method != http.MethodGet {
			http.Error(w, "setup is disabled", http.StatusForbidden)
			return
		}
		http.Redirect(w, r, "/auth/session?next=%2F", http.StatusFound)
		return
	}
	if h.reg != nil && !h.reg.HasActiveUsers(r.Context()) {
		h.reconcileSetupIfDue(r.Context(), time.Now())
	}
	// Setup is only available before any users exist and not in legacy mode.
	registryEmpty := h.reg != nil && h.reg.IsEmpty(r.Context())
	if !setupAvailable(h.mgr.LegacyMode(), h.reg != nil, registryEmpty) {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	if r.Method == http.MethodPost {
		username := strings.TrimSpace(r.FormValue("username"))
		if !h.allowSetupAttempt(w, r) {
			return
		}
		if !h.validSetupToken(r.FormValue("setup_token")) {
			w.WriteHeader(http.StatusForbidden)
			renderPage(w, "setup", struct{ Error string }{"Invalid setup token."})
			return
		}
		password := r.FormValue("password")
		confirm := r.FormValue("confirm")

		if username == "" || password == "" {
			renderPage(w, "setup", struct{ Error string }{"Username and password are required."})
			return
		}
		if password != confirm {
			renderPage(w, "setup", struct{ Error string }{"Passwords do not match."})
			return
		}

		if h.tenantSetup == nil {
			renderPage(w, "setup", struct{ Error string }{"Tenant setup is unavailable."})
			return
		}
		user, err := h.tenantSetup.CreateFirstTenant(r.Context(), registry.CreateUserReq{
			Username: username,
			Password: password,
			Email:    strings.TrimSpace(r.FormValue("email")),
			IsAdmin:  true,
		})
		if err != nil {
			if registry.IsPasswordTooLong(err) {
				w.WriteHeader(http.StatusBadRequest)
				renderPage(w, "setup", struct{ Error string }{"Password is too long; bcrypt accepts at most 72 bytes."})
				return
			}
			log.Printf("tenant setup failed: %v", err)
			renderPage(w, "setup", struct{ Error string }{"Failed to create user. Please try again or contact the administrator."})
			return
		}

		if h.onTenantCreated != nil {
			h.onTenantCreated(user.SchemaName)
		}

		// Auto-login the new user.
		if token, err := h.reg.CreateSession(r.Context(), user.Username, authSessionTTL); err == nil {
			h.setAuthCookie(w, r, token)
		}
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	renderPage(w, "setup", struct{ Error string }{""})
}

const setupReconcileCooldown = 30 * time.Second

func (h *Handler) reconcileSetupIfDue(ctx context.Context, now time.Time) {
	recovery, ok := h.tenantSetup.(interface{ ReconcileNonterminal(context.Context) error })
	if !ok {
		return
	}
	h.setupReconcileMu.Lock()
	if h.setupReconciling || (!h.setupReconcileLast.IsZero() && now.Sub(h.setupReconcileLast) < setupReconcileCooldown) {
		h.setupReconcileMu.Unlock()
		return
	}
	h.setupReconciling = true
	h.setupReconcileLast = now
	h.setupReconcileMu.Unlock()
	defer func() {
		h.setupReconcileMu.Lock()
		h.setupReconciling = false
		h.setupReconcileMu.Unlock()
	}()
	if err := recovery.ReconcileNonterminal(ctx); err != nil {
		log.Printf("tenant setup reconciliation failed: %v", err)
	}
}

// ---- Page handlers ----

func (h *Handler) pageDashboard(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	setLangCookie(w, r)

	br, err := db.GetHealthBriefing(lang)
	if err != nil {
		log.Printf("[DASHBOARD] GetHealthBriefing: %v", err)
	}
	// The legacy dashboard renders the same server-owned factual Today model as
	// the API. It deliberately does not pre-render legacy AI blocks beside the
	// new focal card, which would duplicate or contradict the daily decision.
	data := buildDashboardPageData(h.basePage(r, T(lang, "app_title"), "dashboard"), br, "")

	renderPage(w, "dashboard", data)
}

type readinessServingView struct {
	Has           bool
	Label         string
	Note          string
	Tooltip       string
	Class         string
	LowConfidence bool
}

func buildReadinessServingView(lang string, serving *health.ReadinessServingState) readinessServingView {
	if serving == nil || serving.Status == "" {
		return readinessServingView{}
	}

	status := serving.Status
	class := "neutral"
	switch status {
	case health.ReadinessServingFresh:
		class = "fresh"
	case health.ReadinessServingDataAccruing:
		class = "pending"
	case health.ReadinessServingMissing, health.ReadinessServingStale:
		class = "warning"
	case health.ReadinessServingLowCoverage:
		class = "low"
	case health.ReadinessServingCapped:
		class = "neutral"
	}

	label := T(lang, "readiness_serving_status_"+status)
	if label == "readiness_serving_status_"+status {
		label = T(lang, "readiness_serving_status_capped")
	}

	note := ""
	if status != health.ReadinessServingFresh {
		note = T(lang, "readiness_serving_note_"+status)
		if note == "readiness_serving_note_"+status {
			note = T(lang, "readiness_provisional")
		}
	}

	tooltipParts := []string{T(lang, "readiness_serving_desc_"+status)}
	if tooltipParts[0] == "readiness_serving_desc_"+status {
		tooltipParts[0] = T(lang, "readiness_serving_desc_capped")
	}
	if reason := readinessServingReasonText(lang, serving.Reason); reason != "" {
		tooltipParts = append(tooltipParts, reason)
	}
	if coverage := readinessServingCoverageText(lang, serving.Components); coverage != "" {
		tooltipParts = append(tooltipParts, coverage)
	}

	return readinessServingView{
		Has:           true,
		Label:         label,
		Note:          note,
		Tooltip:       strings.Join(tooltipParts, " "),
		Class:         class,
		LowConfidence: serving.Confidence == health.ReadinessConfidenceLow || status == health.ReadinessServingMissing || status == health.ReadinessServingStale || status == health.ReadinessServingLowCoverage,
	}
}

func readinessServingReasonText(lang, reason string) string {
	if reason == "" {
		return ""
	}
	key := "readiness_serving_reason_" + reason
	text := T(lang, key)
	if text == key {
		return ""
	}
	return text
}

func readinessServingCoverageText(lang string, components []health.ReadinessComponentSummary) string {
	if len(components) == 0 {
		return ""
	}
	total := 0
	ok := 0
	for _, c := range components {
		if !isCoreReadinessComponent(c.Metric) {
			continue
		}
		total++
		if c.Present && c.Freshness == health.ReadinessFreshnessOK {
			ok++
		}
	}
	if total == 0 {
		return ""
	}
	return fmt.Sprintf(T(lang, "readiness_serving_core_coverage"), ok, total)
}

func isCoreReadinessComponent(metric string) bool {
	switch metric {
	case "heart_rate_variability", "resting_heart_rate", "sleep_total":
		return true
	default:
		return false
	}
}

func fmtMinutes(m float64) string {
	h := int(math.Floor(m / 60))
	min := int(math.Round(m)) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, min)
	}
	return fmt.Sprintf("%dm", min)
}

func (h *Handler) pageSleep(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	setLangCookie(w, r)
	data := h.buildSectionPage("sleep", lang, db)
	date := r.URL.Query().Get("date")
	if _, err := health.ParseSleepComparisonDate(date); err != nil {
		date = db.Today()
	}
	if comparison := db.GetSleepDurationComparison(r.Context(), date); comparison != nil {
		data.SleepComparisonTitle, data.SleepComparisonText = health.SleepComparisonText(*comparison, lang)
		data.SleepComparisonDate = comparison.WakeDate
	}
	data.IsAdmin = h.isAdmin(r)
	renderPage(w, "section", data)
}

func (h *Handler) pageCardio(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	setLangCookie(w, r)
	data := h.buildSectionPage("cardio", lang, db)
	data.IsAdmin = h.isAdmin(r)
	renderPage(w, "section", data)
}

func (h *Handler) pageActivity(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	setLangCookie(w, r)
	data := h.buildSectionPage("activity", lang, db)
	data.IsAdmin = h.isAdmin(r)
	renderPage(w, "section", data)
}

func (h *Handler) pageRecovery(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	setLangCookie(w, r)
	data := h.buildSectionPage("recovery", lang, db)
	data.IsAdmin = h.isAdmin(r)
	renderPage(w, "section", data)
}

func (h *Handler) pageMetrics(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	setLangCookie(w, r)
	query := r.URL.Query().Get("q")
	data := h.buildMetricsPageData(r.Context(), lang, query, db)
	data.IsAdmin = h.isAdmin(r)
	renderPage(w, "metrics", data)
}

func (h *Handler) fragmentMetricsList(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	lang := langFromRequest(r)
	query := r.URL.Query().Get("q")
	data := h.buildMetricsPageData(r.Context(), lang, query, db)
	renderFragment(w, "metrics-list", data)
}

// stepDailySeries preserves the original chart envelope for legacy pages.
func (h *Handler) stepDailySeries(w http.ResponseWriter, r *http.Request) {
	if _, ok := metriccontract.Read(w, r); !ok {
		return
	}
	from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to")
	if _, err := time.Parse(time.DateOnly, to); err != nil || !validMetricStart(from, to, from == "") {
		jsonError(w, "expected an inclusive date range in YYYY-MM-DD format", http.StatusBadRequest)
		return
	}
	points, provenance, err := h.tenantDB(r).MetricQuantitiesForContractWithProvenance(r.Context(), "step_count", from, to, "day", "SUM", false)
	if err != nil {
		jsonError(w, "could not read the daily step series", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, struct {
		Bucket     string                   `json:"bucket"`
		Points     []storage.DailyStepPoint `json:"points"`
		Provenance string                   `json:"provenance,omitempty"`
	}{Bucket: "day", Points: points, Provenance: provenance})
}

func validMetricStart(from, to string, all bool) bool {
	if all {
		return from == ""
	}
	_, err := time.Parse(time.DateOnly, from)
	return err == nil && from <= to
}

func (h *Handler) pageMetricDetail(w http.ResponseWriter, r *http.Request) {
	lang := langFromRequest(r)
	setLangCookie(w, r)
	metricName := r.PathValue("name")
	data := struct {
		BasePage
		MetricName  string
		MetricLabel string
	}{
		BasePage:    h.basePage(r, MetricName(lang, metricName), "metrics"),
		MetricName:  metricName,
		MetricLabel: MetricName(lang, metricName),
	}
	renderPage(w, "metric_detail", data)
}

func (h *Handler) pageSettings(w http.ResponseWriter, r *http.Request) {
	setLangCookie(w, r)
	renderPage(w, "settings", h.basePage(r, T(langFromRequest(r), "nav_settings"), "settings"))
}

func (h *Handler) pageAdmin(w http.ResponseWriter, r *http.Request) {
	setLangCookie(w, r)
	data := adminPageData{
		BasePage:      h.basePage(r, T(langFromRequest(r), "admin_title"), "admin"),
		MultiUser:     !h.mgr.LegacyMode(),
		CurrentSchema: h.tenantSchema(r),
	}
	if h.reg != nil && !h.mgr.LegacyMode() {
		users, err := h.reg.ListActiveUsers(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		sortUsersForAdminTabs(users, data.CurrentSchema)
		data.UserTabs = make([]adminUserTab, 0, len(users))
		for _, u := range users {
			data.UserTabs = append(data.UserTabs, adminUserTab{
				Username:   u.Username,
				SchemaName: u.SchemaName,
				Email:      u.Email,
				IsAdmin:    u.IsAdmin,
				Current:    u.SchemaName == data.CurrentSchema,
			})
		}
	}
	renderPage(w, "admin", data)
}

func sortUsersForAdminTabs(users []registry.User, currentSchema string) {
	sort.SliceStable(users, func(i, j int) bool {
		iCurrent := users[i].SchemaName == currentSchema
		jCurrent := users[j].SchemaName == currentSchema
		if iCurrent != jCurrent {
			return iCurrent
		}
		return false
	})
}

type adminUserTab struct {
	Username   string
	SchemaName string
	Email      string
	IsAdmin    bool
	Current    bool
}

type adminPageData struct {
	BasePage
	MultiUser     bool
	CurrentSchema string
	UserTabs      []adminUserTab
}

func (h *Handler) fragmentAdminStatus(w http.ResponseWriter, r *http.Request) {
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	lang := langFromRequest(r)
	status, err := scope.DB.GetCacheStatus()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data := struct {
		Lang        string
		RawCount    int
		MinuteCount int
		HourlyCount int
		DailyCount  int
		LastSync    string
	}{
		Lang:        lang,
		RawCount:    status.RawPoints.Rows,
		MinuteCount: status.MinuteCache.Rows,
		HourlyCount: status.HourlyCache.Rows,
		DailyCount:  status.DailyScores.Rows,
		LastSync:    status.LastSync,
	}
	renderFragment(w, "admin-status", data)
}

// fragmentAdminReadinessContract renders the operational-contract
// preview table (§6.1) as an HTML fragment. Reads from the same
// `LoadOperationalContractRows` storage method as the JSON API
// counterpart so the two views can never drift.
//
// Each row is mapped to display strings here rather than in the
// template so the conditional rendering (pending / unknown / value /
// reason fallbacks) lives in one Go-testable place, with the
// template purely structural.
func (h *Handler) fragmentAdminReadinessContract(w http.ResponseWriter, r *http.Request) {
	days, err := parseOperationalContractDays(r.URL.Query().Get("days"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	scoped := strings.TrimSpace(r.URL.Query().Get("schema"))
	scopes, scopeErr := h.resolveOperationalContractTenants(r, scoped)
	if scopeErr != nil {
		http.Error(w, scopeErr.Error(), scopeErr.code)
		return
	}

	// Pivot the result: rows = (tenant, date), columns = the four
	// chip kinds (recovery, passive, chronic, acute). One cell per
	// chip per row, rendered as the chip value with the
	// baseline/target reason in a hover title — same data the chip
	// would expose in a tooltip on the user-facing dashboard.
	type pivotRow struct {
		Tenant   string
		Date     string
		Recovery chipCell
		Passive  chipCell
		Chronic  chipCell
		Acute    chipCell
	}
	chipSlot := map[string]func(*pivotRow, chipCell){
		storage.SubScoreRecoveryStability: func(p *pivotRow, c chipCell) { p.Recovery = c },
		storage.SubScorePassiveEfficiency: func(p *pivotRow, c chipCell) { p.Passive = c },
		storage.SubScoreChronicLoad:       func(p *pivotRow, c chipCell) { p.Chronic = c },
		storage.SubScoreAcuteRisk:         func(p *pivotRow, c chipCell) { p.Acute = c },
	}

	// Tenant/date → pivot row. Map keyed on `tenant\x00date` so iteration
	// order can come from a sorted slice afterwards.
	byKey := map[string]*pivotRow{}
	order := make([]string, 0, len(scopes)*days)

	from, to := "", ""
	for _, scope := range scopes {
		tf, tt := operationalContractWindow(h, scope.db, scope.schema, days)
		if from == "" {
			from, to = tf, tt
		}
		rows, err := scope.db.LoadOperationalContractRows(tf, tt)
		if err != nil {
			http.Error(w, "load rows for "+scope.schema+": "+err.Error(), http.StatusInternalServerError)
			return
		}
		for _, row := range rows {
			key := scope.schema + "\x00" + row.Date
			pr, ok := byKey[key]
			if !ok {
				pr = &pivotRow{Tenant: scope.schema, Date: row.Date}
				byKey[key] = pr
				order = append(order, key)
			}
			cell := buildChipCell(row)
			if set := chipSlot[row.SubScore]; set != nil {
				set(pr, cell)
			}
		}
	}

	// Sort: tenant ASC, then date DESC (within tenant, most recent first).
	sort.SliceStable(order, func(i, j int) bool {
		a, b := byKey[order[i]], byKey[order[j]]
		if a.Tenant != b.Tenant {
			return a.Tenant < b.Tenant
		}
		return a.Date > b.Date
	})
	view := make([]pivotRow, 0, len(order))
	for _, k := range order {
		view = append(view, *byKey[k])
	}

	data := struct {
		Lang     string
		Rows     []pivotRow
		EmptyMsg string
		From     string
		To       string
	}{
		Lang:     langFromRequest(r),
		Rows:     view,
		From:     from,
		To:       to,
		EmptyMsg: T(langFromRequest(r), "admin_contract_empty"),
	}
	renderFragment(w, "admin-readiness-contract", data)
}

func (h *Handler) fragmentAdminReadinessMonitoring(w http.ResponseWriter, r *http.Request) {
	scoped := strings.TrimSpace(r.URL.Query().Get("schema"))
	scopes, scopeErr := h.resolveOperationalContractTenants(r, scoped)
	if scopeErr != nil {
		http.Error(w, scopeErr.Error(), scopeErr.code)
		return
	}

	type coverageView struct {
		SubScore    string
		TargetKind  string
		Status      string
		Coverage    string
		Window      string
		Floor       string
		Freshness   string
		TopReason   string
		ReasonTitle string
		Issues      string
	}
	type driftView struct {
		SubScore   string
		TargetKind string
		Status     string
		Recent     string
		Baseline   string
		Delta      string
	}
	type unknownView struct {
		SubScore string
		Status   string
		Recent   string
		Baseline string
	}
	type tenantView struct {
		Tenant            string
		AsOf              string
		Status            string
		Coverage          []coverageView
		Drift             []driftView
		Unknown           []unknownView
		SourceEpochAlerts []storage.ReadinessSourceEpochAlert
	}

	lang := langFromRequest(r)
	view := make([]tenantView, 0, len(scopes))
	for _, scope := range scopes {
		asOf := tenantLocalToday(h, scope.db, scope.schema)
		summary, err := scope.db.LoadReadinessMonitoringSummary(asOf)
		if err != nil {
			http.Error(w, "load monitoring for "+scope.schema+": "+err.Error(), http.StatusInternalServerError)
			return
		}
		tv := tenantView{
			Tenant:            scope.schema,
			AsOf:              summary.AsOfDate,
			Status:            summary.OverallStatus,
			SourceEpochAlerts: summary.SourceEpochAlerts,
		}
		for _, row := range summary.CoverageRows {
			tv.Coverage = append(tv.Coverage, coverageView{
				SubScore:    row.SubScore,
				TargetKind:  row.TargetKind,
				Status:      row.Status,
				Coverage:    fmt.Sprintf("%d/%d eligible, %d/%d rows (%s)", row.Eligible, row.Rows, row.Rows, row.ExpectedRows, formatMonitoringPct(row.EligiblePct)),
				Window:      row.WindowFrom + ".." + row.WindowTo,
				Floor:       formatMonitoringPct(row.FloorPct),
				Freshness:   monitoringFreshnessNote(lang, row),
				TopReason:   row.TopReason,
				ReasonTitle: monitoringReasonTitle(row.ReasonCounts),
				Issues:      monitoringIssueSamples(row.IssueSamples),
			})
		}
		for _, row := range summary.DriftRows {
			tv.Drift = append(tv.Drift, driftView{
				SubScore:   row.SubScore,
				TargetKind: row.TargetKind,
				Status:     row.Status,
				Recent:     fmt.Sprintf("%d/%d (%s)", row.RecentPositives, row.RecentEligible, formatMonitoringPct(row.RecentRate)),
				Baseline:   fmt.Sprintf("%d/%d (%s)", row.BaselinePositives, row.BaselineEligible, formatMonitoringPct(row.BaselineRate)),
				Delta:      formatSignedMonitoringPct(row.Delta),
			})
		}
		for _, row := range summary.UnknownRateRows {
			tv.Unknown = append(tv.Unknown, unknownView{
				SubScore: row.SubScore,
				Status:   row.Status,
				Recent:   fmt.Sprintf("%d/%d (%s)", row.RecentUnknown, row.RecentRows, formatMonitoringPct(row.RecentRate)),
				Baseline: fmt.Sprintf("%d/%d (%s)", row.BaselineUnknown, row.BaselineRows, formatMonitoringPct(row.BaselineRate)),
			})
		}
		view = append(view, tv)
	}

	data := struct {
		Lang string
		Rows []tenantView
	}{
		Lang: lang,
		Rows: view,
	}
	renderFragment(w, "admin-readiness-monitoring", data)
}

func setLangCookie(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query().Get("lang"); q == "en" || q == "ru" || q == "sr" {
		http.SetCookie(w, &http.Cookie{
			Name:     "lang",
			Value:    q,
			Path:     "/",
			MaxAge:   60 * 60 * 24 * 365,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

func (h *Handler) listMetrics(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Read(w, r)
	if !ok {
		return
	}
	metrics, err := h.tenantDB(r).ReadMetricCatalog(r.Context(), version == metriccontract.Legacy)
	if err != nil {
		if errors.Is(err, storage.ErrMetricCatalogUnavailable) {
			w.Header().Set("Retry-After", "15")
			http.Error(w, "metric catalog is being prepared", http.StatusServiceUnavailable)
			return
		}
		http.Error(w, "metric catalog unavailable", http.StatusInternalServerError)
		return
	}
	lang := r.URL.Query().Get("lang")
	if lang != "ru" && lang != "sr" {
		lang = "en"
	}
	names := make(map[string]int, len(metrics))
	for _, m := range metrics {
		names[strings.ToLower(strings.TrimSpace(MetricName(lang, m.Name)))]++
	}
	out := make([]clientapi.MetricCatalogItem, 0, len(metrics))
	for _, m := range metrics {
		label := MetricName(lang, m.Name)
		variant := ""
		if names[strings.ToLower(strings.TrimSpace(label))] > 1 {
			variant = fmt.Sprintf(T(lang, "metric_variant_identifier"), m.Name)
		}
		out = append(out, clientapi.MetricCatalogItem{
			Name:         m.Name,
			DisplayName:  label,
			Units:        m.Units,
			UnitStatus:   m.UnitStatus,
			VariantLabel: variant,
			Count:        m.Count,
			Min:          m.Min,
			Max:          m.Max,
		})
	}
	jsonResponse(w, out)
}

func (h *Handler) metricRange(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Read(w, r)
	if !ok {
		return
	}
	metric := r.URL.Query().Get("metric")
	if metric == "" {
		http.Error(w, "metric required", http.StatusBadRequest)
		return
	}
	min, max, err := h.tenantDB(r).MetricDateRangeForContract(metric, version == metriccontract.Legacy)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, clientapi.MetricRangeResponse{Min: min, Max: max})
}

func (h *Handler) derivedMetrics(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	metricName := strings.TrimSpace(query.Get("metric"))
	if _, ok := storage.DerivedMetricDefinitionFor(metricName); !ok {
		jsonError(w, "unknown derived metric", http.StatusBadRequest)
		return
	}
	today := tenantLocalToday(h, h.tenantDB(r), h.tenantSchema(r))
	from := strings.TrimSpace(query.Get("from"))
	to := strings.TrimSpace(query.Get("to"))
	if to == "" {
		to = today
	}
	if from == "" {
		parsed, _ := time.Parse("2006-01-02", to)
		from = parsed.AddDate(0, 0, -30).Format("2006-01-02")
	}
	fromDate, fromErr := time.Parse("2006-01-02", from)
	toDate, toErr := time.Parse("2006-01-02", to)
	if fromErr != nil || toErr != nil || fromDate.After(toDate) {
		jsonError(w, "from and to must be a valid ascending YYYY-MM-DD range", http.StatusBadRequest)
		return
	}
	metrics, err := h.tenantDB(r).ListDerivedMetrics(metricName, from, to)
	if err != nil {
		jsonError(w, "failed to read derived metrics", http.StatusInternalServerError)
		return
	}
	out := make([]clientapi.DerivedMetricValue, 0, len(metrics))
	for _, metric := range metrics {
		value := clientapi.DerivedMetricValue{
			MetricName:     metric.MetricName,
			MetricDate:     metric.MetricDate,
			ValueType:      metric.ValueType,
			ValueNumeric:   metric.ValueNumeric,
			ValueText:      metric.ValueText,
			ValueTimestamp: metric.ValueTimestamp,
			Unit:           metric.Unit,
			State:          metric.State,
			FormulaVersion: metric.FormulaVersion,
			CalculatedAt:   metric.CalculatedAt,
			FinalizedAt:    metric.FinalizedAt,
		}
		if len(metric.ValueJSON) != 0 {
			_ = json.Unmarshal(metric.ValueJSON, &value.ValueJSON)
		}
		out = append(out, value)
	}
	jsonResponse(w, clientapi.DerivedMetricsResponse{
		Metric: metricName,
		From:   from,
		To:     to,
		Values: out,
	})
}

func (h *Handler) sleepDurationBalance(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	date := strings.TrimSpace(r.URL.Query().Get("date"))
	if date == "" {
		date = tenantLocalToday(h, db, h.tenantSchema(r))
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		jsonError(w, "date must be YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	// This is deterministic local accounting, never a provider call. The save
	// is idempotent and lets a newly created Goal yield an honest incomplete
	// response immediately rather than an empty card until another ingest.
	value, err := db.SleepDurationBalanceForDisplay(r.Context(), date, time.Now())
	if err != nil {
		jsonError(w, "failed to calculate sleep duration balance", http.StatusInternalServerError)
		return
	}
	jsonResponse(w, clientapi.NewSleepDurationBalanceResponse(value))
}

func (h *Handler) sleepGoal(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	today := tenantLocalToday(h, db, h.tenantSchema(r))
	switch r.Method {
	case http.MethodGet:
		date := strings.TrimSpace(r.URL.Query().Get("date"))
		if date == "" {
			date = today
		}
		if _, err := time.Parse("2006-01-02", date); err != nil {
			jsonError(w, "date must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		goal, err := db.GetEffectiveSleepGoal(r.Context(), date)
		if err != nil {
			jsonError(w, "failed to load sleep goal", http.StatusInternalServerError)
			return
		}
		response := clientapi.SleepGoalResponse{}
		if goal != nil {
			response.Goal = &clientapi.SleepGoalValue{EffectiveDate: goal.EffectiveDate, GoalHours: goal.Hours, Version: goal.Version}
		}
		jsonResponse(w, response)
	case http.MethodPut:
		defer r.Body.Close()
		var request clientapi.SleepGoalRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&request); err != nil {
			jsonError(w, "invalid sleep goal request", http.StatusBadRequest)
			return
		}
		if _, err := time.Parse("2006-01-02", request.EffectiveDate); err != nil || request.EffectiveDate == "" {
			jsonError(w, "effective_date must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		goal := health.SleepGoal{EffectiveDate: request.EffectiveDate, Hours: request.GoalHours, Version: "manual-goal-v1"}
		if err := health.ValidateSleepGoal(goal); err != nil {
			jsonError(w, "goal_hours must be between 3 and 14", http.StatusBadRequest)
			return
		}
		if err := db.SaveSleepGoal(r.Context(), goal, time.Now()); err != nil {
			jsonError(w, "failed to save sleep goal", http.StatusInternalServerError)
			return
		}
		// Refresh today's materialized window immediately. Historical windows
		// are recalculated on their own read path so changing a goal cannot turn
		// an older stored number into a silently current claim.
		if _, err := db.ReconcileSleepDurationBalance(r.Context(), today, time.Now()); err != nil {
			log.Printf("sleep goal saved; defer balance refresh: %v", err)
		}
		jsonResponse(w, clientapi.SleepGoalResponse{Goal: &clientapi.SleepGoalValue{EffectiveDate: goal.EffectiveDate, GoalHours: goal.Hours, Version: goal.Version}})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (h *Handler) syncCheckpoint(w http.ResponseWriter, r *http.Request) {
	ts, err := h.tenantDB(r).GetLatestMetricDate()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]int64{"latest_unix": ts})
}

func (h *Handler) latestMetricValues(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Read(w, r)
	if !ok {
		return
	}
	vals, err := h.tenantDB(r).LatestMetricsForContract(version == metriccontract.Legacy)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if vals == nil {
		vals = []storage.LatestValue{}
	}
	jsonResponse(w, vals)
}

func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) {
	resp, err := h.tenantDB(r).GetDashboard()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, resp)
}

func (h *Handler) clientSession(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, clientapi.SessionResponse{
		IsAdmin: ctxdb.IsAdminFromContext(r.Context()),
	})
}

func (h *Handler) metricData(w http.ResponseWriter, r *http.Request) {
	version, ok := metriccontract.Read(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	metric := q.Get("metric")
	if q.Get("view") == "catalog" {
		h.catalogSeries(w, r)
		return
	}
	if metric == "" {
		http.Error(w, "metric required", http.StatusBadRequest)
		return
	}
	db := h.tenantDB(r)

	from := q.Get("from")
	to := q.Get("to")
	bucket := q.Get("bucket")
	view, dateRange := q.Get("view"), q.Get("range")
	quantity, all := view == "quantity", dateRange == "all"
	if (view != "" && view != "full" && !quantity) || (dateRange != "" && !all) ||
		(quantity && q.Get("by_source") != "" && q.Get("by_source") != "0") || (all && (!quantity || bucket != "day" || from != "")) {
		jsonError(w, "unsupported metric view, source or range combination", http.StatusBadRequest)
		return
	}

	if to == "" || (from == "" && !all) {
		tenantToday, _ := time.Parse(time.DateOnly, db.Today())
		if from == "" && !all {
			from = tenantToday.AddDate(0, 0, -7).Format(time.DateOnly)
		}
		if to == "" {
			to = tenantToday.Format(time.DateOnly)
		}
	}
	toDate, toErr := time.Parse(time.DateOnly, to)
	if toErr != nil || !validMetricStart(from, to, all) {
		http.Error(w, "from and to must be a valid ascending YYYY-MM-DD range", http.StatusBadRequest)
		return
	}

	if bucket == "" {
		fromDate, _ := time.Parse(time.DateOnly, from)
		days := int(toDate.Sub(fromDate).Hours()/24) + 1
		switch {
		case days <= 1:
			bucket = "minute"
		case days <= 14:
			bucket = "hour"
		default:
			bucket = "day"
		}
	}
	if bucket != "minute" && bucket != "hour" && bucket != "day" {
		http.Error(w, "bucket must be minute, hour, or day", http.StatusBadRequest)
		return
	}

	aggFunc := q.Get("agg")
	if quantity {
		effective := storage.CurrentMetricAggregation(metric, "")
		if version == metriccontract.Legacy {
			effective = storage.LegacyMetricQuantityAggregation(metric)
		}
		switch aggFunc {
		case "", effective:
			aggFunc = effective
		case "MIN", "MAX":
			// Select the actual observation extremum from each bucket.
		default:
			jsonError(w, "unsupported aggregation for this metric quantity", http.StatusBadRequest)
			return
		}
	} else if version == metriccontract.Current {
		aggFunc = storage.CurrentMetricAggregation(metric, aggFunc)
	} else if aggFunc == "" {
		switch metric {
		case "step_count", "active_energy", "basal_energy_burned",
			"apple_exercise_time", "apple_stand_time", "flights_climbed",
			"walking_running_distance", "time_in_daylight", "apple_stand_hour":
			aggFunc = "SUM"
		default:
			aggFunc = "AVG"
		}
	}

	if quantity {
		points, provenance, err := db.MetricQuantitiesForContractWithProvenance(r.Context(), metric, from, to, bucket, aggFunc, version == metriccontract.Legacy)
		if err != nil {
			jsonError(w, "could not read metric quantities", http.StatusInternalServerError)
			return
		}
		if points == nil {
			points = []storage.MetricQuantityPoint{}
		}
		jsonResponse(w, clientapi.MetricQuantityResponse{Metric: metric, Bucket: bucket, Agg: aggFunc, Points: points, Provenance: provenance})
		return
	}
	if q.Get("by_source") == "1" {
		sourcePoints, serr := db.MetricDataBySourceForContractContext(r.Context(), metric, from, to+" 23:59:59", bucket, aggFunc, version == metriccontract.Legacy)
		if serr == nil {
			jsonResponse(w, clientapi.MetricDataResponse{
				Metric:         metric,
				Bucket:         bucket,
				Agg:            aggFunc,
				BySource:       true,
				PointsBySource: sourcePoints,
			})
			return
		}
		if version == metriccontract.Current {
			jsonError(w, "could not read per-source metrics", http.StatusInternalServerError)
			return
		}
	}

	points, err := db.MetricDataForContractContext(r.Context(), metric, from, to+" 23:59:59", bucket, aggFunc, version == metriccontract.Legacy)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	jsonResponse(w, clientapi.MetricDataResponse{
		Metric:  metric,
		Bucket:  bucket,
		Agg:     aggFunc,
		Points:  points,
		Summary: clientapi.NewMetricDataSummary(points, aggFunc),
	})
}

func (h *Handler) readinessHistory(w http.ResponseWriter, r *http.Request) {
	days, _ := strconv.Atoi(r.URL.Query().Get("days"))
	pts, provenance, err := h.tenantDB(r).GetReadinessHistoryWithProvenance(r.Context(), days)
	if errors.Is(err, storage.ErrReadinessHistoryBusy) || errors.Is(err, context.DeadlineExceeded) {
		http.Error(w, "readiness history temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if pts == nil {
		pts = []health.ReadinessPoint{}
	}
	jsonResponse(w, clientapi.ReadinessHistoryResponse{Points: pts, Provenance: provenance, Change: clientapi.NewReadinessChange(pts)})
}

// energyHistory serves the EnergyBank trend chart in two modes:
//
//	?granularity=day  (default) — legacy day-level behaviour, reads EOD
//	                              snapshots from daily_scores. Kept for
//	                              backward compatibility and AI verdict
//	                              history context.
//	?granularity=hour            — v2 behaviour, reads 5-min buckets
//	                              from energy_snapshots over the last
//	                              ?hours= hours.
//
// Response shapes differ between modes (different data sources, no
// way to lossless-merge pre-v2 days into v2 buckets), so the
// `granularity` field in the response identifies which schema the
// `points` array uses. Empty `points` is the correct response for a
// fresh tenant where v2 hasn't accumulated yet — the UI hides the
// sparkline instead of rendering a flat line over no data.
func (h *Handler) energyHistory(w http.ResponseWriter, r *http.Request) {
	gran := r.URL.Query().Get("granularity")
	if gran == "" {
		gran = "day"
	}

	switch gran {
	case "day":
		days := 14
		if d := r.URL.Query().Get("days"); d != "" {
			if n, err := strconv.Atoi(d); err == nil && n > 0 && n <= 365 {
				days = n
			}
		}
		pts, err := h.tenantDB(r).GetEnergyHistory(days)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if pts == nil {
			pts = []storage.EnergyHistoryPoint{}
		}
		jsonResponse(w, clientapi.EnergyHistoryDayResponse{
			Granularity: "day",
			Points:      pts,
		})
	case "hour":
		hours := 72
		if hq := r.URL.Query().Get("hours"); hq != "" {
			if n, err := strconv.Atoi(hq); err == nil && n > 0 && n <= 720 {
				hours = n
			}
		}
		// Resolve TZ at request time so a tenant who edits
		// /settings.timezone sees the new offset immediately, without
		// a server restart. Empty TZ falls back to UTC silently — the
		// orchestrator's tenantTZOrUTC helper (cmd/server/main.go)
		// already log-warns about the misconfiguration on every
		// ingest for this same tenant, so doubling that warning here
		// would only spam the logs without telling an operator
		// anything new. Intentionally simpler than the writer path,
		// not an oversight.
		tz := h.tenantDB(r).GetNotifyConfig(storage.NotifyConfig{}).Timezone
		if tz == "" {
			tz = "UTC"
		}
		pts, err := h.tenantDB(r).GetEnergyHistoryV2(r.Context(), tz, hours)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		formulaVersion := 0
		if len(pts) > 0 {
			formulaVersion = pts[len(pts)-1].FormulaVersion
		}
		jsonResponse(w, clientapi.EnergyHistoryHourResponse{
			Granularity:    "hour",
			FormulaVersion: formulaVersion,
			Points:         pts,
		})
	default:
		http.Error(w, "granularity must be 'day' or 'hour'", http.StatusBadRequest)
	}
}

// sectionCatalogue is the source of truth for which detail pages
// exist on the server. Adding a new section means appending an
// entry here AND providing the matching i18n keys
// (section_<key>_title / section_<key>_subtitle) plus the
// sectionMeta entry handled by sectionAPI. New entries appear on
// iOS automatically without an App Store release (issue #89).
//
// Sleep intentionally omitted: it has its own dedicated card on
// the Today screen rather than a Trends navigation row. If a
// future iOS surface needs the sleep entry too, add it here.
var sectionCatalogue = []struct {
	Key  string
	Icon string
}{
	{"cardio", "heart"},
	{"activity", "activity"},
	{"recovery", "leaf"},
}

func (h *Handler) sectionsCatalogue(w http.ResponseWriter, r *http.Request) {
	lang := supportedLang(r.URL.Query().Get("lang"))
	out := make([]clientapi.SectionCatalogueEntry, 0, len(sectionCatalogue))
	for _, s := range sectionCatalogue {
		out = append(out, clientapi.SectionCatalogueEntry{
			Key:      s.Key,
			Title:    T(lang, "section_"+s.Key+"_title"),
			Subtitle: T(lang, "section_"+s.Key+"_subtitle"),
			Icon:     s.Icon,
		})
	}
	jsonResponse(w, clientapi.SectionsResponse{Sections: out})
}

func (h *Handler) sectionAPI(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if _, ok := sectionMeta[key]; !ok {
		http.Error(w, "unknown section", http.StatusNotFound)
		return
	}
	// Use the same resolver the HTML section pages use so /cardio and
	// /api/section/cardio agree on locale even when the lang comes from
	// the cookie rather than the query (CodeRabbit, PR #15).
	lang := langFromRequest(r)
	data := h.buildSectionPage(key, lang, h.tenantDB(r))

	out := clientapi.SectionResponse{
		Key:      data.SectionKey,
		Title:    data.SectionTitle,
		Summary:  data.Summary,
		Details:  []clientapi.SectionDetail{}, // never nil — clients prefer [] over null
		Charts:   []clientapi.SectionChart{},
		Explains: []clientapi.SectionExplain{},
	}
	for _, d := range data.Details {
		out.Details = append(out.Details, clientapi.SectionDetail{
			Label: d.Label, Value: d.Value, Trend: d.Trend, Note: d.Note,
		})
	}
	for _, c := range data.Charts {
		out.Charts = append(out.Charts, clientapi.SectionChart{
			Metric: c.Metric, Agg: c.Agg, Label: c.Label, Unit: c.Unit,
			Color: c.Color, ColorDark: c.ColorDark,
			Type: c.Type, Stacked: c.Stacked, Virtual: c.Virtual,
		})
	}
	for _, e := range data.Explains {
		out.Explains = append(out.Explains, clientapi.SectionExplain{
			Title: e.Title, Body: e.Body,
		})
	}
	jsonResponse(w, out)
}

// supportedLang clamps untrusted query input to the en/ru/sr whitelist.
// Any other value (including unknown locales like "fr") falls back to "en"
// so junk values can't pollute the AI cache or trigger provider regen on
// dead-data languages.
func supportedLang(q string) string {
	if q == "en" || q == "ru" || q == "sr" {
		return q
	}
	return "en"
}

func (h *Handler) healthBriefing(w http.ResponseWriter, r *http.Request) {
	lang := supportedLang(r.URL.Query().Get("lang"))
	db := h.tenantDB(r)
	schema := h.tenantSchema(r)
	resp, err := db.GetHealthBriefing(lang)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Briefing returns immediately. AIInsight is read from cache only — never
	// blocks on the AI provider. If empty, kick off async regen so the next poll on
	// /api/ai-briefing returns content. Clients should fetch the AI narrative
	// from /api/ai-briefing separately and update their UI when it arrives,
	// instead of waiting on this endpoint.
	if resp != nil {
		today := db.Today()
		resp.SleepDurationComparison = db.GetSleepDurationComparison(r.Context(), today)
		if resp.SleepDurationComparison != nil {
			resp.SleepDurationComparison.ExplanationKey = health.SleepDurationExplanationKey
		}
		resp.AIInsight = db.GetAIInsightCombined(today, lang)
		if resp.AIInsight == "" {
			aiDefaults := h.mgr.AIDefaultsFor(r.Context(), schema)
			db.EnsureTodayAIInsightAsync(db.GetAIConfig(aiDefaults), lang)
		}
	}
	jsonResponse(w, resp)
}

// todayInsights exposes a cache-safe factual Today snapshot. It is deliberately
// today-only: historical detail continues to use the established section and
// metric endpoints and can never cause provider work.
func (h *Handler) todayInsights(w http.ResponseWriter, r *http.Request) {
	lang := supportedLang(r.URL.Query().Get("lang"))
	if _, present := r.URL.Query()["date"]; present {
		http.Error(w, "today-insights does not accept date", http.StatusBadRequest)
		return
	}
	db := h.tenantDB(r)
	schema := h.tenantSchema(r)
	w.Header().Set("Cache-Control", "private, no-store")
	snapshot, err := db.BuildTodayInsightSnapshot(r.Context(), lang, time.Now())
	if snapshot == nil {
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		} else {
			http.Error(w, "today insight snapshot unavailable", http.StatusServiceUnavailable)
		}
		return
	}
	if snapshot.Date != db.Today() {
		// Do not relabel yesterday's latest sample as Today. The client can
		// retain its last factual response and retry after ingestion catches up.
		http.Error(w, "today insight data unavailable", http.StatusServiceUnavailable)
		return
	}
	aiCfg := db.GetAIConfig(h.mgr.AIDefaultsFor(r.Context(), schema))
	narrativeMode := storage.TodayInsightsB1NarrativeMode(db, aiCfg)
	// An approval for the retired explanatory narrative is not an approval for
	// independent AI opinions. This contract is preview-only until its own
	// frozen-corpus gate and rollout receive separate authorization.
	if narrativeMode == storage.TodayInsightsB1NarrativeModeApproved {
		narrativeMode = storage.TodayInsightsB1NarrativeModeDisabled
		if storage.TodayInsightsB1PreviewEnabled(db) {
			narrativeMode = storage.TodayInsightsB1NarrativeModePreview
		}
	}
	retainAI := narrativeMode != storage.TodayInsightsB1NarrativeModeDisabled && aiCfg.Enabled()
	// Retain pre-release accepted prose before a fast replacement can save null
	// or invalidate the old cache. Keep it separate from generation evidence.
	var lastGoodAI map[string]storage.LastGoodAIInsight
	if retainAI {
		lastGoodAI, err = db.GetLastGoodAIInsights(r.Context(), lang, snapshot.Date)
		if err != nil {
			log.Printf("today AI insight: read display history: %v", err)
		}
	}
	anyAIInsightEligible := false
	for _, slot := range todayInsightNarrativeSlots {
		if _, eligible := health.BuildAIInsightInput(snapshot, lang, slot, nil); eligible {
			anyAIInsightEligible = true
			break
		}
	}
	if narrativeMode == storage.TodayInsightsB1NarrativeModeDisabled {
		// The deterministic snapshot is the product baseline. Do not spend a
		// provider call merely because an installation has general AI settings.
		// A tenant-only preview is separately visible in the response mode.
		aiCfg = storage.AIConfig{}
	}
	if aiCfg.Enabled() && !anyAIInsightEligible {
		// B1 does not paraphrase ordinary current-context cards. Present their
		// server text as factual instead of showing an artificial "updating"
		// state or spending a provider request that cannot add a permitted claim.
		aiCfg = storage.AIConfig{}
	}
	materialHash := health.DailyInsightMaterialHash(snapshot)
	providerFingerprint := storage.AIInsightGenerationFingerprint(aiCfg, lang)
	snapshotPayload, err := json.Marshal(snapshot)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	bundle, err := db.GetDailyInsightBundle(snapshot.Date, lang)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if bundle == nil || bundle.MaterialInputHash != materialHash || bundle.ProviderFingerprint != providerFingerprint {
		if err := db.UpsertDailyInsightSnapshot(r.Context(), storage.DailyInsightBundle{
			Date: snapshot.Date, Lang: lang, MaterialInputHash: materialHash,
			DecisionID: snapshot.DecisionID, SchemaVersion: health.DailyInsightSnapshotVersion,
			PolicyVersion: health.DailyInsightPolicyVersion, PromptRevision: storage.DailyInsightNarrativeStaticRevision(),
			ProviderFingerprint: providerFingerprint, Snapshot: snapshotPayload,
		}); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		bundle, err = db.GetDailyInsightBundle(snapshot.Date, lang)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if bundle == nil {
		http.Error(w, "today insight bundle unavailable", http.StatusServiceUnavailable)
		return
	}
	// The factual bundle remains one atomic snapshot. AI opinions are additive
	// and never overwrite its server-owned primary or domain insights.
	fresh := bundle.MaterialInputHash == materialHash && bundle.ProviderFingerprint == providerFingerprint
	slotStates := make([]clientapi.TodayInsightSlotGeneration, 0, 4)
	if !anyAIInsightEligible {
		slotStates = disabledTodayInsightNarrativeSlots(true)
	} else if !aiCfg.Enabled() || !fresh {
		state := storage.DailyInsightStateDisabled
		if aiCfg.Enabled() && !fresh {
			state = storage.DailyInsightStateCold
		}
		for _, slot := range todayInsightNarrativeSlots {
			slotStates = append(slotStates, clientapi.TodayInsightSlotGeneration{Key: slot, State: state, FreshForSnapshot: fresh})
		}
	} else {
		snapshot, slotStates, err = resolveTodayAIInsights(r.Context(), db, snapshot, aiCfg, lang, providerFingerprint)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if retainAI {
		snapshot = applyLastGoodAIInsights(snapshot, lastGoodAI)
	}
	state, retryAfter := aggregateTodayInsightGeneration(slotStates)
	jsonResponse(w, clientapi.TodayInsightsResponse{
		DailyInsightSnapshot: snapshot,
		Generation: clientapi.TodayInsightsGeneration{
			State: state, NarrativeMode: narrativeMode, FreshForSnapshot: fresh || !anyAIInsightEligible, RetryAfterSeconds: retryAfter, Slots: slotStates,
		},
	})
}

var todayInsightNarrativeSlots = []string{health.DailyInsightNarrativeOverallSlot, "sleep", "recovery", "energy"}

func disabledTodayInsightNarrativeSlots(fresh bool) []clientapi.TodayInsightSlotGeneration {
	slots := make([]clientapi.TodayInsightSlotGeneration, 0, len(todayInsightNarrativeSlots))
	for _, slot := range todayInsightNarrativeSlots {
		slots = append(slots, clientapi.TodayInsightSlotGeneration{Key: slot, State: storage.DailyInsightStateDisabled, FreshForSnapshot: fresh})
	}
	return slots
}

// todayInsightNarrativeSlotEntryFresh is deliberately strict: ready prose is
// renderable only when both the current material and the provider review
// fingerprint match. This is the final UI guard behind the storage save guard.
func todayInsightNarrativeSlotEntryFresh(entry storage.DailyInsightNarrativeSlot, found bool, materialHash, providerFingerprint string) bool {
	return found && entry.MaterialInputHash == materialHash && entry.ProviderFingerprint == providerFingerprint
}

// aggregateTodayInsightGeneration preserves the additive legacy state while
// slot-level consumers can observe exactly which explanation is refreshing.
func aggregateTodayInsightGeneration(slots []clientapi.TodayInsightSlotGeneration) (string, int) {
	if len(slots) == 0 {
		return storage.DailyInsightStateDisabled, 0
	}
	eligible, retryAfter := 0, 0
	states := make(map[string]bool, len(slots))
	for _, slot := range slots {
		states[slot.State] = true
		if slot.State != storage.DailyInsightStateDisabled {
			eligible++
		}
		if slot.RetryAfterSeconds > retryAfter {
			retryAfter = slot.RetryAfterSeconds
		}
	}
	if eligible == 0 {
		return storage.DailyInsightStateDisabled, 0
	}
	for _, state := range []string{storage.DailyInsightStateGenerating, storage.DailyInsightStateCold, storage.DailyInsightStateFailed} {
		if states[state] {
			return state, retryAfter
		}
	}
	return storage.DailyInsightStateReady, retryAfter
}

// aiBriefing serves the per-block AI narrative. Today retains non-blocking
// generation; an explicit historical date is cache-only and can never trigger
// provider work.
func (h *Handler) aiBriefing(w http.ResponseWriter, r *http.Request) {
	lang := supportedLang(r.URL.Query().Get("lang"))
	db := h.tenantDB(r)
	schema := h.tenantSchema(r)
	today := db.Today()
	date, dateErr := resolveAIBriefingDate(r.URL.Query().Get("date"), today)
	if dateErr != nil {
		http.Error(w, dateErr.Error(), http.StatusBadRequest)
		return
	}

	aiDefaults := h.mgr.AIDefaultsFor(r.Context(), schema)
	aiCfg := db.GetAIConfig(aiDefaults)

	blocks := db.GetAIBlocks(date, lang)
	combined := db.GetAIInsightCombined(date, lang)
	var decision *health.DailyDecision
	var recommendation *storage.AIBlock
	if date == today {
		if briefing, err := db.GetHealthBriefing(lang); err != nil {
			log.Printf("ai briefing decision: %v", err)
		} else if briefing != nil {
			decision = briefing.DailyDecision
		}
		recommendation = db.GetAIBlock(today, lang, "RECOMMENDATION")
	}
	freshForDecision := recommendation != nil && decision != nil &&
		storage.PlanMatchesDecision(recommendation.InputsHash, decision.ID)
	if date == today && decision != nil && !freshForDecision {
		// A decision changed after this bundle was generated. New clients use
		// FreshForDecision/Plan, but released clients still render Insight,
		// Summary, and Recommendation directly. Keep explanatory evidence while
		// withholding both action-bearing fields until the replacement is ready.
		blocks = blocksForDecisionFreshness(blocks, false)
		combined = storage.CombineAIBlocks(blocks)
	}

	// The bundle cache verifier is cheap on matching input. Calling it for a
	// stale decision ensures a late health update replaces a morning plan;
	// historical reads remain cache-only.
	if date == today && aiCfg.Enabled() && (combined == "" || !freshForDecision) {
		db.EnsureTodayAIInsightAsync(aiCfg, lang)
	}

	// `sections[]` is the canonical shape going forward: an ordered array
	// of `{key, header, body}` entries with the localized header inline.
	// New clients can render a server-added block without a per-key lookup.
	//
	// The legacy `blocks` map, combined `insight`, and named top-level
	// block fields stay for backward compatibility. The released iOS model
	// still consumes those representations and does not decode sections[];
	// the web dashboard pre-renders insight template-side.
	ls := health.GetStrings(lang)
	// Canonical block order matches the morning report (notify/report.go)
	// so the dashboard, Telegram, and iOS all render the same sequence.
	type blockSpec struct{ wireKey, dbKey, headerKey string }
	blockOrder := []blockSpec{
		{"summary", "SYNTHESIS", "ai_insight_title"},
		{"sleep", "SLEEP", "ai_block_sleep_header"},
		{"yesterday", "YESTERDAY", "ai_block_yesterday_header"},
		{"recovery", "RECOVERY", "ai_block_recovery_header"},
		{"energy", "ENERGY", "ai_block_energy_header"},
		{"recommendation", "RECOMMENDATION", "ai_block_recommendation_header"},
	}
	sections := make([]clientapi.AIBriefingSection, 0, len(blockOrder))
	for _, b := range blockOrder {
		body := blocks[b.dbKey]
		if body == "" {
			continue
		}
		sections = append(sections, clientapi.AIBriefingSection{
			Key:    b.wireKey,
			Header: ls[b.headerKey],
			Body:   body,
		})
	}

	response := clientapi.NewAIBriefingResponse(
		date,
		lang,
		combined,
		sections,
		blocks,
		date == today && db.AIRegenInFlight(lang),
		!aiCfg.Enabled(),
	)
	if statuses, err := db.GetAIGenerationStatuses(r.Context(), date, lang); err == nil {
		for i := range statuses {
			if statuses[i].Pipeline == "morning" && statuses[i].Slot == "bundle" {
				response.Generation = &statuses[i]
				break
			}
		}
	}
	if date == today && aiCfg.Enabled() && !freshForDecision {
		previousDate, previousText, generatedAt, err := db.GetPreviousAIBriefing(lang, today)
		if err != nil {
			log.Printf("ai briefing previous: %v", err)
		} else if previousText != "" {
			response.Previous = &clientapi.PreviousAIBriefing{SourceDate: previousDate, Text: previousText, GeneratedAt: generatedAt}
		}
	}
	response.FreshForDecision = freshForDecision
	if decision != nil {
		response.DecisionID = decision.ID
	}
	if freshForDecision && recommendation != nil {
		response.UpdatedAt = &recommendation.UpdatedAt
		response.Plan = &clientapi.AIBriefingPlan{
			Title:        decision.Label,
			Body:         recommendation.Text,
			EvidenceKeys: decision.SignalKeys,
		}
	}
	jsonResponse(w, response)
}

// blocksForDecisionFreshness returns a presentation-safe copy of AI blocks.
// SYNTHESIS is hidden with RECOMMENDATION because the legacy API falls back
// from recommendation to summary, and either may prescribe a stale action.
func blocksForDecisionFreshness(blocks map[string]string, fresh bool) map[string]string {
	if fresh {
		return blocks
	}
	out := make(map[string]string, len(blocks))
	for key, text := range blocks {
		out[key] = text
	}
	delete(out, "SYNTHESIS")
	delete(out, "RECOMMENDATION")
	return out
}

func resolveAIBriefingDate(rawDate, today string) (string, error) {
	rawDate = strings.TrimSpace(rawDate)
	if rawDate == "" {
		return today, nil
	}
	parsed, err := time.Parse("2006-01-02", rawDate)
	if err != nil || parsed.Format("2006-01-02") != rawDate {
		return "", fmt.Errorf("invalid date: expected YYYY-MM-DD")
	}
	if rawDate > today {
		return "", fmt.Errorf("future date is not allowed")
	}
	return rawDate, nil
}

func (h *Handler) adminStatus(w http.ResponseWriter, r *http.Request) {
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	status, err := scope.DB.GetCacheStatus()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	status.TelegramEnabled = h.mgr.TestNotifyFor(scope.Schema) != nil
	legacy, current, unversioned, unsupported := metriccontract.Counts()
	w.Header().Set("X-Health-Metrics-Legacy-Requests", strconv.FormatUint(legacy, 10))
	w.Header().Set("X-Health-Metrics-Current-Requests", strconv.FormatUint(current, 10))
	w.Header().Set("X-Health-Metrics-Unversioned-Requests", strconv.FormatUint(unversioned, 10))
	w.Header().Set("X-Health-Metrics-Unsupported-Requests", strconv.FormatUint(unsupported, 10))
	jsonResponse(w, status)
}

func (h *Handler) adminBackfill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	backfill := h.mgr.BackfillFor(scope.Schema)
	if backfill == nil {
		http.Error(w, "backfill not configured", http.StatusServiceUnavailable)
		return
	}
	force := r.URL.Query().Get("force") == "1"
	backfill(force)
	msg := "incremental backfill scheduled for " + scope.Schema
	if force {
		msg = "full rebuild started for " + scope.Schema
	}
	jsonResponse(w, clientapi.CacheBackfillResponse{Status: "ok", Message: msg, Schema: scope.Schema})
}

// adminReadinessRedesignBackfill runs the Phase 0 sub-score writers
// (Recovery Stability, Passive Efficiency) against [from, to].
//
// Query params:
//
//	from        YYYY-MM-DD (required)
//	to          YYYY-MM-DD (required, ≥ from)
//	sub_score   recovery_stability | passive_efficiency | all   (default: all)
//	force       "1" to lift the 90-day soft cap up to ~5 years
//	schema      tenant schema override (admin cross-tenant only)
//
// Execution is synchronous: returns when both writers finish. With a
// large range this can take tens of seconds; idempotent on every PK
// so retries are safe. Schema health is reported in the response so
// the operator can confirm Phase 0 storage is intact after the run.
func (h *Handler) adminReadinessRedesignBackfill(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	q := r.URL.Query()
	from := strings.TrimSpace(q.Get("from"))
	to := strings.TrimSpace(q.Get("to"))
	if from == "" || to == "" {
		http.Error(w, "from and to are required (YYYY-MM-DD)", http.StatusBadRequest)
		return
	}
	fromT, err := time.Parse("2006-01-02", from)
	if err != nil {
		http.Error(w, "from must be YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	toT, err := time.Parse("2006-01-02", to)
	if err != nil {
		http.Error(w, "to must be YYYY-MM-DD", http.StatusBadRequest)
		return
	}
	if toT.Before(fromT) {
		http.Error(w, "to must be on or after from", http.StatusBadRequest)
		return
	}

	// Range guard. Soft cap 90 days protects against accidental
	// full-history runs. force=1 lifts it to 5 years (1825 days) —
	// beyond that, the operator should chunk the run.
	const softCapDays = 90
	const hardCapDays = 1825
	force := q.Get("force") == "1"
	days := int(toT.Sub(fromT).Hours()/24) + 1
	cap := softCapDays
	if force {
		cap = hardCapDays
	}
	if days > cap {
		http.Error(w, fmt.Sprintf("range of %d days exceeds cap of %d days (pass force=1 for up to %d)",
			days, cap, hardCapDays), http.StatusBadRequest)
		return
	}

	requested := strings.TrimSpace(q.Get("sub_score"))
	if requested == "" {
		requested = "all"
	}
	wantRecovery := requested == "all" || requested == storage.SubScoreRecoveryStability
	wantPassive := requested == "all" || requested == storage.SubScorePassiveEfficiency
	wantAcute := requested == "all" || requested == storage.SubScoreAcuteRisk
	wantChronic := requested == "all" || requested == storage.SubScoreChronicLoad
	if !wantRecovery && !wantPassive && !wantAcute && !wantChronic {
		http.Error(w, "sub_score must be one of: recovery_stability, passive_efficiency, acute_risk, chronic_load, all",
			http.StatusBadRequest)
		return
	}

	// Tenant resolution — mirror adminBackfill's schema= override path.
	schema := h.tenantSchema(r)
	db := h.tenantDB(r)
	if target := strings.TrimSpace(q.Get("schema")); target != "" && target != schema {
		if h.reg == nil {
			http.Error(w, "registry not available", http.StatusServiceUnavailable)
			return
		}
		users, err := h.reg.ListActiveUsers(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		known := false
		for _, u := range users {
			if u.SchemaName == target {
				known = true
				break
			}
		}
		if !known {
			http.Error(w, "unknown schema", http.StatusBadRequest)
			return
		}
		all := h.mgr.ActiveDBs(r.Context())
		got, ok := all[target]
		if !ok || got == nil {
			http.Error(w, "tenant DB pool not initialised", http.StatusServiceUnavailable)
			return
		}
		db = got
		schema = target
	}
	if db == nil {
		http.Error(w, "no tenant DB available", http.StatusServiceUnavailable)
		return
	}

	type runResult = clientapi.ReadinessBackfillResult
	results := map[string]runResult{}

	if wantRecovery {
		n, err := db.BackfillRecoveryStabilitySnapshots(from, to)
		res := runResult{Written: n}
		if err != nil {
			res.Error = err.Error()
		}
		results[storage.SubScoreRecoveryStability] = res
	}
	if wantPassive {
		n, err := db.BackfillPassiveEfficiencySnapshots(from, to)
		res := runResult{Written: n}
		if err != nil {
			res.Error = err.Error()
		}
		results[storage.SubScorePassiveEfficiency] = res
	}
	if wantAcute {
		n, err := db.BackfillAcuteRiskSnapshots(from, to)
		res := runResult{Written: n}
		if err != nil {
			res.Error = err.Error()
		}
		results[storage.SubScoreAcuteRisk] = res
	}
	if wantChronic {
		n, err := db.BackfillChronicLoadSnapshots(from, to)
		res := runResult{Written: n}
		if err != nil {
			res.Error = err.Error()
		}
		results[storage.SubScoreChronicLoad] = res
	}

	schemaHealth := storage.RedesignStorageStatus{Healthy: true}
	if err := db.VerifyReadinessRedesignSchema(); err != nil {
		schemaHealth = storage.RedesignStorageStatus{Healthy: false, Error: err.Error()}
	}

	// Echo the effective chronic_load config the writer actually used,
	// so an operator backfilling a non-`health` tenant can confirm at a
	// glance whether the run used per-tenant overrides or fell back to
	// the calibrated defaults. Always populated, even when wantChronic
	// is false — useful when chaining backfills.
	_, chronicCfg := db.LoadChronicLoadConfig()
	// The redesign writers can change the readiness context used by today's
	// decision. Route the affected tenant through the same causal refresh as
	// ingest; the HTTP response remains synchronous only for the requested
	// historical writer operation.
	if refresh := h.mgr.BackfillDatesFor(schema); refresh != nil {
		refresh([]string{db.Today()})
	}

	jsonResponse(w, clientapi.ReadinessBackfillResponse{
		Schema: schema,
		From:   from,
		To:     to,
		Days:   days,
		Force:  force,
		Config: chronicCfg,
		Scores: results,
		Health: schemaHealth,
	})
}

// adminReadinessRedesignConfig handles GET/POST
// /api/admin/readiness-redesign/config — inspect (GET) or override
// (POST) the Chronic Load calibration thresholds on a per-tenant
// basis. Admin only.
//
// GET — returns the effective config without running a backfill.
// Schema selectable via `?schema=<tenant_schema>`. Useful as a runbook
// step before backfilling a non-`health` tenant.
//
// POST — body is `{"chronic_load.min_acute_density": <int>,
// "chronic_load.min_breach_days": <int>}` (either or both keys).
// Writes to the tenant's `<schema>.settings` table directly, not
// the global registry — the two are separate stores and the chronic
// thresholds are intentionally per-tenant.
//
// The general /api/admin/settings endpoint deliberately does NOT
// accept these keys: it routes to the global registry and silently
// drops anything outside the AI provider allow-list, which would look
// like success from the operator's side. This endpoint is the
// supported way to apply the override.
func (h *Handler) adminReadinessRedesignConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	schema := h.tenantSchema(r)
	db := h.tenantDB(r)
	if target := strings.TrimSpace(r.URL.Query().Get("schema")); target != "" && target != schema {
		if h.reg == nil {
			http.Error(w, "registry not available", http.StatusServiceUnavailable)
			return
		}
		users, err := h.reg.ListActiveUsers(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		known := false
		for _, u := range users {
			if u.SchemaName == target {
				known = true
				break
			}
		}
		if !known {
			http.Error(w, "unknown schema", http.StatusBadRequest)
			return
		}
		all := h.mgr.ActiveDBs(r.Context())
		got, ok := all[target]
		if !ok || got == nil {
			http.Error(w, "tenant DB pool not initialised", http.StatusServiceUnavailable)
			return
		}
		db = got
		schema = target
	}
	if db == nil {
		http.Error(w, "no tenant DB available", http.StatusServiceUnavailable)
		return
	}

	if r.Method == http.MethodPost {
		// Strongly-typed body: only positive ints, only the two keys.
		// Reject everything else explicitly so a typo in a key name
		// produces a 400 instead of a silent no-op.
		var body map[string]int
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON: expected object of {key: int}", http.StatusBadRequest)
			return
		}
		if len(body) == 0 {
			http.Error(w, "body is empty; expected at least one of "+
				storage.SettingChronicLoadMinAcuteDensity+", "+
				storage.SettingChronicLoadMinBreachDays, http.StatusBadRequest)
			return
		}
		allowed := map[string]bool{
			storage.SettingChronicLoadMinAcuteDensity: true,
			storage.SettingChronicLoadMinBreachDays:   true,
		}
		toSave := make(map[string]string, len(body))
		for k, v := range body {
			if !allowed[k] {
				http.Error(w, "unknown key "+k+"; allowed: "+
					storage.SettingChronicLoadMinAcuteDensity+", "+
					storage.SettingChronicLoadMinBreachDays, http.StatusBadRequest)
				return
			}
			if v <= 0 {
				http.Error(w, k+" must be a positive integer; got "+strconv.Itoa(v),
					http.StatusBadRequest)
				return
			}
			toSave[k] = strconv.Itoa(v)
		}
		if err := db.SaveSettings(toSave); err != nil {
			http.Error(w, "save settings: "+err.Error(), http.StatusInternalServerError)
			return
		}
		// Echo the post-write effective config so the operator confirms
		// in one round-trip that the override took.
	}

	_, status := db.LoadChronicLoadConfig()
	jsonResponse(w, clientapi.ChronicLoadSettings{
		Schema: schema,
		Config: status,
	})
}

// adminReadinessRedesignChipCalibrations is the read + recompute
// surface for the per-tenant binary-chip cutoffs (§6.1). GET returns
// the current `chip_calibrations` rows without touching them; POST
// runs `RecomputeChipCalibrations` for the resolved tenant, then
// returns the post-write state.
//
//	GET  /api/admin/readiness-redesign/chip-calibrations?schema=<tenant|all>
//	POST /api/admin/readiness-redesign/chip-calibrations?schema=<tenant>
//
// Tenant scope rules:
//
//   - GET: `schema` omitted → request tenant; `schema=<name>` → that
//     tenant; `schema=all` → every registered tenant (read-only
//     aggregation, useful for the admin pivot view).
//   - POST: `schema` omitted → request tenant; `schema=<name>` → that
//     tenant; `schema=all` is **rejected with 400** — recompute is a
//     destructive write on storage and must not cascade across every
//     tenant from a single click. An operator wanting to recompute
//     every tenant has to do it explicitly per tenant, with the
//     selector switched between each call.
//
// Response shape:
//
//	{
//	  "tenants": ["health", ...],
//	  "rows": [
//	    {"tenant":"health", "sub_score":"acute_risk", ...},
//	    ...
//	  ]
//	}
//
// On POST the response also carries `recompute_results` per tenant
// (one entry per chip target) so an operator sees what happened in
// one round-trip without re-querying.
func (h *Handler) adminReadinessRedesignChipCalibrations(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scoped := strings.TrimSpace(r.URL.Query().Get("schema"))
	// `schema=all` is read-only — never let it expand to a multi-
	// tenant recompute. The UI button passes the explicit selector
	// value (or nothing); a curl caller posting ?schema=all could
	// otherwise cascade across every tenant by accident.
	if r.Method == http.MethodPost && scoped == "all" {
		http.Error(w, "schema=all is not allowed on POST: recompute is per-tenant; pick one explicitly",
			http.StatusBadRequest)
		return
	}
	scopes, scopeErr := h.resolveOperationalContractTenants(r, scoped)
	if scopeErr != nil {
		http.Error(w, scopeErr.Error(), scopeErr.code)
		return
	}

	type calRow = clientapi.ChipCalibrationRow
	type tenantRecompute = clientapi.ChipRecompute

	resp := clientapi.ChipCalibrationResponse{
		Tenants: tenantSchemas(scopes),
	}
	if r.Method == http.MethodPost {
		recompute := make([]tenantRecompute, 0, len(scopes))
		for _, scope := range scopes {
			// Anchor on each tenant's local today so the calibration
			// window selects the correct edge day at the local
			// midnight boundary — tenants in different time zones
			// resolve to different dates, and that's intentional.
			asOf := tenantLocalToday(h, scope.db, scope.schema)
			results, err := scope.db.RecomputeChipCalibrations(asOf)
			if err != nil {
				http.Error(w, "recompute "+scope.schema+": "+err.Error(), http.StatusInternalServerError)
				return
			}
			recompute = append(recompute, tenantRecompute{Tenant: scope.schema, Results: results})
		}
		resp.Results = recompute
	}

	allRows := make([]calRow, 0, len(scopes)*len(chipCalibrationConfigs))
	for _, scope := range scopes {
		rows, err := scope.db.ListChipCalibrations()
		if err != nil {
			http.Error(w, "list "+scope.schema+": "+err.Error(), http.StatusInternalServerError)
			return
		}
		for _, c := range rows {
			allRows = append(allRows, calRow{Tenant: scope.schema, ChipCalibration: c})
		}
	}
	resp.Rows = allRows
	jsonResponse(w, resp)
}

// chipCalibrationConfigs is a UI-side hint of how many rows to
// pre-allocate per tenant. Storage defines the same list but at
// package-private scope; duplicating two constants here is cheaper
// than exporting writer internals.
var chipCalibrationConfigs = []struct{ SubScore, TargetKind string }{
	{storage.SubScoreAcuteRisk, storage.TargetKindEventT1T3},
	{storage.SubScoreChronicLoad, storage.TargetKindChronicLabel},
}

// adminReadinessRedesignOperationalContract returns one row per
// (tenant, date, chip_config) for the last N days, joining
// `naive_baselines.predicted_value` / `reason` with
// `target_snapshots.eligibility_reason`. Implements the §6.1
// "Deliverable" — operator preview of what each chip would render,
// validated against the contract, before any UI ships.
//
// GET /api/admin/readiness-redesign/operational-contract?days=14&schema=<tenant|all>
//
// `days` defaults to 14, capped at 90.
//
// Tenant scope (read-only, same resolver as the chip-calibrations
// GET path):
//
//   - omitted     → request tenant only (safe default)
//   - `<name>`    → that tenant
//   - `all`       → every registered tenant (admin pivot view —
//     needed to validate the contract across tenants
//     after a config retune without flipping admin
//     sessions)
func (h *Handler) adminReadinessRedesignOperationalContract(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	days, err := parseOperationalContractDays(r.URL.Query().Get("days"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	scoped := strings.TrimSpace(r.URL.Query().Get("schema"))
	tenants, scopeErr := h.resolveOperationalContractTenants(r, scoped)
	if scopeErr != nil {
		http.Error(w, scopeErr.Error(), scopeErr.code)
		return
	}

	type rowOut = clientapi.OperationalRow
	out := make([]rowOut, 0, len(tenants)*days*4)
	from, to := "", ""
	for _, ten := range tenants {
		// Each tenant gets its own TZ-aware window. Different tenants
		// can sit in different time zones, so the date set isn't
		// shared — the response carries each tenant's window via the
		// rows themselves (date col); `from`/`to` echo the first
		// tenant's window for the operator's at-a-glance reference.
		tf, tt := operationalContractWindow(h, ten.db, ten.schema, days)
		if from == "" {
			from, to = tf, tt
		}
		rows, loadErr := ten.db.LoadOperationalContractRows(tf, tt)
		if loadErr != nil {
			http.Error(w, "load rows for "+ten.schema+": "+loadErr.Error(), http.StatusInternalServerError)
			return
		}
		for _, r := range rows {
			out = append(out, rowOut{Tenant: ten.schema, OperationalContractRow: r})
		}
	}

	jsonResponse(w, clientapi.OperationalReport{
		From:    from,
		To:      to,
		Days:    days,
		Tenants: tenantSchemas(tenants),
		Rows:    out,
	})
}

// adminReadinessRedesignMonitoring returns a read-only per-tenant
// summary for plan §6.4: target coverage, classifier positive-rate
// drift, source-epoch gaps, and chip unknown/pending rates.
//
// GET /api/admin/readiness-redesign/monitoring?schema=<tenant|all>
func (h *Handler) adminReadinessRedesignMonitoring(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scoped := strings.TrimSpace(r.URL.Query().Get("schema"))
	scopes, scopeErr := h.resolveOperationalContractTenants(r, scoped)
	if scopeErr != nil {
		http.Error(w, scopeErr.Error(), scopeErr.code)
		return
	}

	type tenantSummary = clientapi.MonitoringRow
	rows := make([]tenantSummary, 0, len(scopes))
	for _, scope := range scopes {
		asOf := tenantLocalToday(h, scope.db, scope.schema)
		summary, err := scope.db.LoadReadinessMonitoringSummary(asOf)
		if err != nil {
			http.Error(w, "load monitoring for "+scope.schema+": "+err.Error(), http.StatusInternalServerError)
			return
		}
		rows = append(rows, tenantSummary{Tenant: scope.schema, ReadinessMonitoringSummary: summary})
	}
	jsonResponse(w, clientapi.MonitoringReport{
		Tenants: tenantSchemas(scopes),
		Rows:    rows,
	})
}

// operationalContractScope is one tenant resolved for the
// operational-contract surface.
type operationalContractScope struct {
	schema string
	db     *storage.DB
}

// operationalContractHTTPError carries a status code with the error so
// the handler can surface specific 400 / 503 paths cleanly.
type operationalContractHTTPError struct {
	code int
	msg  string
}

func (e *operationalContractHTTPError) Error() string { return e.msg }

// resolveOperationalContractTenants picks the set of (schema, db)
// pairs the surface should query. Default is **the request's own
// tenant** — multi-tenant aggregation must be opted into explicitly
// via `?schema=all`, so a Recompute click without a tenant selector
// can't accidentally cascade across every registered tenant. The
// preview surface in admin.html opts in by passing `?schema=all`
// in its hx-get URL when no tenant is selected.
//
// Schemas returned in sorted order so the admin table render is
// stable across reloads.
func (h *Handler) resolveOperationalContractTenants(r *http.Request, scoped string) ([]operationalContractScope, *operationalContractHTTPError) {
	if scoped == "all" {
		var all map[string]*storage.DB
		if h.mgr != nil {
			all = h.mgr.ActiveDBs(r.Context())
		}
		if len(all) == 0 {
			// Legacy / test fallback — no tenants registered, use
			// request context.
			db := h.tenantDB(r)
			if db == nil {
				return nil, &operationalContractHTTPError{code: http.StatusServiceUnavailable, msg: "no tenant DB available"}
			}
			return []operationalContractScope{{schema: h.tenantSchema(r), db: db}}, nil
		}
		schemas := make([]string, 0, len(all))
		for s := range all {
			schemas = append(schemas, s)
		}
		sort.Strings(schemas)
		out := make([]operationalContractScope, 0, len(schemas))
		for _, s := range schemas {
			out = append(out, operationalContractScope{schema: s, db: all[s]})
		}
		return out, nil
	}
	if scoped != "" {
		// Fallback for legacy / handler-test contexts where the
		// manager isn't populated but the request's own tenant DB
		// matches the requested schema. Keeps `?schema=<own>` working
		// in single-tenant mode and in tests that build a bare
		// Handler{} but inject one tenant via ctxdb.
		if h.tenantSchema(r) == scoped {
			if db := h.tenantDB(r); db != nil {
				return []operationalContractScope{{schema: scoped, db: db}}, nil
			}
		}
		if h.mgr != nil {
			if got, err := h.mgr.GetOrCreate(r.Context(), scoped); err == nil && got != nil {
				return []operationalContractScope{{schema: scoped, db: got}}, nil
			}
		}
		return nil, &operationalContractHTTPError{code: http.StatusBadRequest, msg: "unknown schema"}
	}
	// Default: request tenant only. Safe for both GET (admin sees
	// their own tenant by default) and POST (recompute targets the
	// admin's own tenant, not everyone). Multi-tenant aggregation
	// requires the explicit `all` opt-in above.
	db := h.tenantDB(r)
	if db == nil {
		return nil, &operationalContractHTTPError{code: http.StatusServiceUnavailable, msg: "no tenant DB available"}
	}
	return []operationalContractScope{{schema: h.tenantSchema(r), db: db}}, nil
}

// chipCell is one rendered cell in the operational-contract pivot
// table: short text plus a hover title.
type chipCell struct {
	Text  string
	Title string
}

// isBinaryChip reports whether the sub-score uses the chip-
// calibration threshold rule (acute_risk + chronic_load). Continuous
// chips (recovery_stability, passive_efficiency) render their value
// directly without an elevated/ok decision.
func isBinaryChip(subScore string) bool {
	return subScore == storage.SubScoreAcuteRisk ||
		subScore == storage.SubScoreChronicLoad
}

// buildChipCell turns one storage row into the cell shown in the
// pivot table. The text follows a four-step decision tree:
//
//  1. PredictedValue nil → "unknown" (baseline reason set) or
//     "pending" (no naive_baselines row).
//  2. Binary chip, no calibration row → "calibrating" — the writer
//     hasn't built up enough history yet (see chip_calibrations
//     status enum).
//  3. Binary chip, calibration active → "elevated" when value >=
//     cutoff, "ok" otherwise.
//  4. Continuous chip (Recovery / Passive) → render the raw value.
//
// Title always carries baseline=… · target=… · epoch=… so an
// operator can read the supporting reasons on hover, plus the
// `cutoff=…` audit field on binary chips so the threshold the
// system actually used is one mouseover away.
func buildChipCell(row storage.OperationalContractRow) chipCell {
	cell := chipCell{}
	switch {
	case row.SourceEpochChanged:
		cell.Text = "unknown"
	case row.PredictedValue == nil && row.BaselineReason != nil:
		cell.Text = "unknown"
	case row.PredictedValue == nil:
		cell.Text = "pending"
	case isBinaryChip(row.SubScore):
		if row.Cutoff == nil ||
			(row.CalibrationStatus != nil && *row.CalibrationStatus != storage.ChipCalibrationStatusActive) {
			cell.Text = "calibrating"
		} else if *row.PredictedValue >= *row.Cutoff {
			cell.Text = "elevated"
		} else {
			cell.Text = "ok"
		}
	default:
		cell.Text = fmt.Sprintf("%.3f", *row.PredictedValue)
	}

	var parts []string
	if row.PredictedValue != nil {
		parts = append(parts, fmt.Sprintf("value=%.3f", *row.PredictedValue))
	}
	if row.Cutoff != nil {
		parts = append(parts, fmt.Sprintf("cutoff=%.3f", *row.Cutoff))
	}
	if row.CalibrationStatus != nil {
		parts = append(parts, "calibration="+*row.CalibrationStatus)
	}
	if row.BaselineReason != nil {
		parts = append(parts, "baseline="+*row.BaselineReason)
	}
	if row.SourceEpochChanged {
		parts = append(parts, "baseline="+storage.ChipReasonSourceEpochChange)
	}
	if row.TargetEligibilityReason != nil {
		parts = append(parts, "target="+*row.TargetEligibilityReason)
	}
	if row.SourceEpoch != nil && *row.SourceEpoch != "" {
		parts = append(parts, "epoch="+*row.SourceEpoch)
	}
	if row.CurrentSourceEpoch != nil && *row.CurrentSourceEpoch != "" && row.SourceEpochChanged {
		parts = append(parts, "current_epoch="+*row.CurrentSourceEpoch)
	}
	cell.Title = strings.Join(parts, " · ")
	return cell
}

func formatMonitoringPct(v float64) string {
	return fmt.Sprintf("%.0f%%", v*100)
}

func formatSignedMonitoringPct(v float64) string {
	return fmt.Sprintf("%+.0f%%", v*100)
}

func monitoringReasonTitle(reasons map[string]int) string {
	if len(reasons) == 0 {
		return ""
	}
	keys := make([]string, 0, len(reasons))
	for k := range reasons {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, reasons[k]))
	}
	return strings.Join(parts, " · ")
}

func monitoringIssueSamples(samples []storage.ReadinessCoverageIssue) string {
	if len(samples) == 0 {
		return ""
	}
	parts := make([]string, 0, len(samples))
	for _, sample := range samples {
		if sample.Reason == "" {
			sample.Reason = "unknown"
		}
		detail := sample.Date + " " + sample.Reason
		if sample.CaptureClass != "" {
			detail += " (" + sample.CaptureClass + ")"
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, " · ")
}

func monitoringFreshnessNote(lang string, row storage.ReadinessCoverageRow) string {
	if row.InputStalenessStatus == "" || row.InputStalenessStatus == storage.MonitoringStatusOK {
		if row.InputStableTo == "" {
			return ""
		}
		return fmt.Sprintf(T(lang, "admin_monitoring_inputs_stable_through"), row.InputStableTo)
	}
	if row.InputStableTo == "" {
		return fmt.Sprintf(T(lang, "admin_monitoring_inputs_stale_reason"), row.InputStalenessStatus, row.InputStalenessReason)
	}
	return fmt.Sprintf(T(lang, "admin_monitoring_inputs_stale_by"),
		row.InputStalenessStatus, row.InputStalenessDays, row.InputStableTo)
}

func tenantSchemas(scopes []operationalContractScope) []string {
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		out = append(out, s.schema)
	}
	return out
}

// parseOperationalContractDays validates the `days` query parameter
// for both the JSON and fragment surfaces. Empty → 14 (default).
// Returns (clampedDays, nil) on success, (0, err) on invalid input.
// Clamps at 90 — anything larger should go through the backfill
// endpoint or direct SQL, this surface is for at-a-glance validation.
func parseOperationalContractDays(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 14, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("days must be a positive integer")
	}
	if n > 90 {
		n = 90
	}
	return n, nil
}

// tenantLocalToday returns today's YYYY-MM-DD date in the tenant's
// REPORT_TZ. Resolution: settings.timezone → env REPORT_TZ → UTC.
// Used by every readiness-redesign admin surface so date-based
// operations (preview window, chip recompute, etc.) anchor on the
// same local calendar as the writers — fixes the same class of
// midnight-boundary bug closed in #109.
//
// h.mgr may be nil in tests that build a bare Handler{}; we fall
// back to UTC rather than panicking.
func tenantLocalToday(h *Handler, db *storage.DB, schema string) string {
	var tz string
	if h.mgr != nil {
		tz = db.GetNotifyConfig(h.mgr.NotifyDefaultsFor(schema)).Timezone
	}
	if tz == "" {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	return time.Now().In(loc).Format("2006-01-02")
}

// operationalContractWindow computes (from, to) date strings for the
// preview, anchored on the tenant's local today via tenantLocalToday.
func operationalContractWindow(h *Handler, db *storage.DB, schema string, days int) (from, to string) {
	to = tenantLocalToday(h, db, schema)
	toT, err := time.Parse("2006-01-02", to)
	if err != nil {
		// Cannot fail in practice — tenantLocalToday only emits valid
		// YYYY-MM-DD. Guard for defence-in-depth: fall back to UTC
		// now so the preview still loads.
		toT = time.Now().UTC()
		to = toT.Format("2006-01-02")
	}
	fromT := toT.AddDate(0, 0, -(days - 1))
	return fromT.Format("2006-01-02"), to
}

// userSettings handles profile settings on the authenticated tenant connection.
func (h *Handler) userSettings(w http.ResponseWriter, r *http.Request) {
	db := h.tenantDB(r)
	schema := h.tenantSchema(r)
	if target := strings.TrimSpace(r.URL.Query().Get("schema")); target != "" && target != schema {
		if !ctxdb.IsAdminFromContext(r.Context()) {
			http.Error(w, "admin required for schema override", http.StatusForbidden)
			return
		}
		scope, scopeErr := h.resolveAdminTenantScope(r)
		if scopeErr != nil {
			writeStatusError(w, scopeErr)
			return
		}
		db = scope.DB
		schema = scope.Schema
	}

	if r.Method == http.MethodPost {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		allowed := map[string]bool{
			storage.PreferredSleepSourceSetting: true,
			"telegram_token":                    true, "telegram_chat_id": true, "report_lang": true,
			"timezone":               true,
			"report_morning_weekday": true, "report_morning_weekend": true,
			"report_evening_weekday": true, "report_evening_weekend": true,
			"report_daytime_enabled": true, "report_daytime_start_hour": true, "report_daytime_end_hour": true,
		}
		clean := make(map[string]string)
		for k, v := range body {
			if allowed[k] {
				clean[k] = v
			}
		}
		if err := validateDaytimeSettings(clean, db.GetNotifyConfig(h.mgr.NotifyDefaultsFor(schema))); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Distinguish "client explicitly posted telegram_token" from
		// "client omitted the field on a partial POST". Without this
		// signal, partial saves that touch only timezone (or any
		// other non-token field) would trip the first-clear-delete
		// branch on env-backed tenants and silently unregister the
		// env bot's webhook. UI today sends every field, but the API
		// is partial-friendly and external clients exist.
		_, tokenPosted := clean["telegram_token"]

		// Snapshot RAW + EXISTENCE of the per-tenant Telegram fields
		// before the write. Three pieces of state matter for the
		// webhook diff:
		//   1. oldRawToken: stored value (or "" if absent or empty)
		//   2. oldTokenRowExists: row present in settings table at
		//      all — distinguishes "operator never touched" (row
		//      absent, env fallback active) from "operator previously
		//      cleared" (row='').
		//   3. notifyDefaults.Token: env/default fallback that
		//      GetNotifyConfig would have used — i.e. the bot that
		//      the system has been effectively addressing.
		//
		// The first-clear transition (operator clears the field on a
		// tenant that was env-fallback'd) collapses oldRawToken ==
		// newRawToken == "" with GetSetting, so the plain raw diff
		// misses it. shouldFirstClearDelete catches that — its policy
		// is unit-tested in webhook_dispatch_test.go.
		notifyDefaults := h.mgr.NotifyDefaultsFor(schema)
		oldRawToken := db.GetSetting("telegram_token", "")
		oldRawChat := db.GetSetting("telegram_chat_id", "")
		oldTokenRowExists := db.GetSettingExists("telegram_token")
		oldEffectiveToken := oldRawToken
		if oldEffectiveToken == "" {
			oldEffectiveToken = notifyDefaults.Token
		}
		oldToday := db.Today()

		if err := db.SaveUserSettings(r.Context(), clean); err != nil {
			if errors.Is(err, storage.ErrUnknownSleepSource) {
				http.Error(w, "unknown sleep source", http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		newRawToken := db.GetSetting("telegram_token", "")
		newRawChat := db.GetSetting("telegram_chat_id", "")

		// First-clear special case (see shouldFirstClearDelete doc).
		// All four conditions matter — partial POST, prior row state,
		// post-save raw, and env fallback presence.
		oldForDiff := oldRawToken
		if shouldFirstClearDelete(tokenPosted, oldTokenRowExists, newRawToken, oldEffectiveToken) {
			oldForDiff = oldEffectiveToken
		}

		// Best-effort webhook re-registration. Settings save has
		// already succeeded — Telegram-side outcome lives in a
		// separate badge. See dispatchWebhookDiffRaw for the contract.
		h.dispatchWebhookDiffRaw(r.Context(), schema,
			storage.NotifyConfig{Token: oldForDiff, ChatID: oldRawChat},
			storage.NotifyConfig{Token: newRawToken, ChatID: newRawChat})
		if _, langChanged := clean["report_lang"]; langChanged {
			if refresh := h.mgr.BackfillDatesFor(schema); refresh != nil {
				refresh([]string{db.Today()})
			}
		}
		if _, timezoneChanged := clean["timezone"]; timezoneChanged {
			if refresh := h.mgr.BackfillDatesFor(schema); refresh != nil {
				refresh([]string{oldToday, db.Today()})
			}
		}

		jsonResponse(w, clientapi.SettingsUpdateResponse{Status: "ok"})
		return
	}

	notifyDefaults := h.mgr.NotifyDefaultsFor(schema)
	cfg := db.GetNotifyConfig(notifyDefaults)
	preferred, sources, err := db.SleepSourcePreference(r.Context())
	if err != nil {
		http.Error(w, "could not load sleep sources", http.StatusInternalServerError)
		return
	}
	if sources == nil {
		sources = []string{}
	}
	out := clientapi.NotificationSettingsResponse{
		PreferredSleepSource: preferred, SleepSources: sources,
		TelegramToken: cfg.Token, TelegramChatID: cfg.ChatID, ReportLang: cfg.Lang, Timezone: cfg.Timezone,
		MorningWeekday: cfg.MorningWeekdayHour, MorningWeekend: cfg.MorningWeekendHour,
		EveningWeekday: cfg.EveningWeekdayHour, EveningWeekend: cfg.EveningWeekendHour,
		DaytimeEnabled: cfg.DaytimeEnabled, DaytimeStartHour: cfg.DaytimeStartHour, DaytimeEndHour: cfg.DaytimeEndHour,
		Enabled: cfg.Enabled(),
	}
	// Identity: who the caller is logged in as. Lets native clients show
	// "Logged in as X · Tenant Y" without a separate /api/me round-trip,
	// and helps catch mis-configured API keys early. Skipped in legacy
	// single-user mode where there's no registry concept of users; that
	// keeps the documented "legacy omits identity fields" contract from
	// drifting if registry behaviour ever changes.
	if h.reg != nil && !h.mgr.LegacyMode() {
		if u, err := h.reg.GetBySchema(r.Context(), schema); err == nil && u != nil {
			out.Username = u.Username
			out.Tenant = u.SchemaName
			out.IsAdmin = &u.IsAdmin
		}
	}
	jsonResponse(w, out)
}

type adminAISettingsRequest = clientapi.AdminAISettingsRequest

func buildAdminAISettingsUpdate(body adminAISettingsRequest) (map[string]string, error) {
	body.Provider = strings.TrimSpace(body.Provider)
	provider, err := ai.GetProvider(body.Provider)
	if err != nil {
		return nil, err
	}
	descriptor := provider.Descriptor()
	body.Model = strings.TrimSpace(body.Model)
	if body.Model == "" {
		body.Model = descriptor.DefaultModel
	}
	if body.MaxOutputTokens < 200 || body.MaxOutputTokens > 128000 {
		return nil, fmt.Errorf("max_output_tokens must be in [200, 128000]")
	}
	body.ReasoningEffort = strings.TrimSpace(body.ReasoningEffort)
	if descriptor.SupportsReasoning {
		if body.ReasoningEffort == "" {
			body.ReasoningEffort = descriptor.DefaultReasoning
		}
		if !ai.ValidReasoningEffortForProviderModel(body.Provider, body.Model, body.ReasoningEffort) {
			return nil, fmt.Errorf("invalid reasoning_effort")
		}
	} else {
		body.ReasoningEffort = ""
	}
	clean := map[string]string{
		"ai_provider":                       body.Provider,
		"ai_max_output_tokens":              strconv.Itoa(body.MaxOutputTokens),
		body.Provider + "_model":            body.Model,
		body.Provider + "_reasoning_effort": body.ReasoningEffort,
	}
	if body.ClearAPIKey {
		clean[body.Provider+"_api_key"] = ""
	} else if key := strings.TrimSpace(body.APIKey); key != "" {
		clean[body.Provider+"_api_key"] = key
	}
	return clean, nil
}

func adminAISettingsPayload(aiCfg storage.AIConfig) clientapi.AdminAISettingsResponse {
	providers := make([]clientapi.AIProviderSettings, 0)
	for _, descriptor := range ai.ProviderDescriptors() {
		settings := aiCfg.SettingsFor(descriptor.ID)
		model := settings.Model
		if model == "" {
			model = descriptor.DefaultModel
		}
		reasoning := settings.ReasoningEffort
		if reasoning == "" {
			reasoning = descriptor.DefaultReasoning
		}
		providers = append(providers, clientapi.AIProviderSettings{
			ID:                descriptor.ID,
			DisplayName:       descriptor.DisplayName,
			DefaultModel:      descriptor.DefaultModel,
			SupportsReasoning: descriptor.SupportsReasoning,
			ReasoningEfforts:  descriptor.ReasoningEfforts,
			Placeholder:       descriptor.APIKeyPlaceholder,
			Configured:        settings.APIKey != "",
			Model:             model,
			ReasoningEffort:   reasoning,
		})
	}
	return clientapi.AdminAISettingsResponse{
		Provider:        aiCfg.Provider,
		MaxOutputTokens: aiCfg.MaxOutputTokens,
		Enabled:         aiCfg.Enabled(),
		Providers:       providers,
	}
}

// adminAISettings handles GET/POST /api/admin/settings — installation-wide
// AI provider configuration, admin only.
//
// AI config is installation-wide: writes go to
// `health_registry.global_settings`, reads layer that on top of env
// defaults (see Manager.AIDefaultsFor). Per-tenant overrides in
// `<schema>.settings` still win, but the admin UI no longer creates new
// per-tenant entries — one save reaches every tenant whose own config is
// blank, including non-admin users like Maria.
func (h *Handler) adminAISettings(w http.ResponseWriter, r *http.Request) {
	schema := h.tenantSchema(r)

	if r.Method == http.MethodPost {
		if h.reg == nil {
			http.Error(w, "registry unavailable", http.StatusInternalServerError)
			return
		}
		var body adminAISettingsRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		clean, err := buildAdminAISettingsUpdate(body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if err := h.reg.SaveGlobalSettings(r.Context(), clean); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// A provider/model/prompt policy change invalidates generation inputs
		// for every tenant inheriting global defaults. The registered callback
		// uses the derived-state coordinator and is non-blocking.
		for tenantSchema := range h.mgr.AllDBs() {
			if refresh := h.mgr.BackfillDatesFor(tenantSchema); refresh != nil {
				refresh(nil)
			}
		}
		jsonResponse(w, clientapi.SettingsUpdateResponse{Status: "ok"})
		return
	}

	// Show the installation-wide values (global + env), NOT the admin's own
	// tenant override. Otherwise saving a new global key and refreshing
	// would re-display whatever legacy `<schema>.settings.gemini_*` row the
	// admin has — making the form look like the save didn't take. The
	// settings page exists to manage the global default; tenant overrides
	// are deliberately invisible here.
	aiCfg := h.mgr.AIDefaultsFor(r.Context(), schema)
	jsonResponse(w, adminAISettingsPayload(aiCfg))
}

// adminEnergySettings handles GET/POST /api/admin/energy-settings —
// v2.2 stress-drain coefficients (Beta, ZThreshold, StressDrainEnabled).
// Per-tenant (writes to <schema>.settings, not the global registry)
// because the §4.5 validation rubric clears these independently per
// user; tying them to a global setting would either over-restrict
// (one user's failing rubric blocks all) or leak (one user's tuned
// β applies to everyone). Admin-only to keep the non-production
// placeholder default (β=0.8) from being flipped on without an
// operator who understands the validation gate.
func (h *Handler) adminEnergySettings(w http.ResponseWriter, r *http.Request) {
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	db := scope.DB

	if r.Method == http.MethodPost {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		// Validate each v2.2 stress-drain knob before persisting.
		// Whitelist alone wasn't enough — someone POSTing
		// `energy.beta=-1` or `=100` would silently break the bank
		// once StressDrainEnabled is flipped on. Bounds match the
		// `min`/`max` attributes on the admin.html inputs so the
		// UI and server agree on what's reasonable; tightening
		// upper bounds later (e.g. when cohort study clamps β to
		// a narrow range) only requires updating these two checks.
		// Flagged by CodeRabbit on PR #60.
		if v, ok := body["energy.beta"]; ok {
			beta, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || beta < 0 || beta > 5 {
				http.Error(w, "energy.beta must be a number in [0, 5]", http.StatusBadRequest)
				return
			}
		}
		if v, ok := body["energy.z_threshold"]; ok {
			z, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil || z < 0 || z > 3 {
				http.Error(w, "energy.z_threshold must be a number in [0, 3]", http.StatusBadRequest)
				return
			}
		}
		if v, ok := body["energy.stress_drain_enabled"]; ok {
			if _, err := strconv.ParseBool(strings.TrimSpace(v)); err != nil {
				http.Error(w, "energy.stress_drain_enabled must be true/false", http.StatusBadRequest)
				return
			}
		}
		// Whitelist the three v2.2 keys — Alpha / AlphaFactor /
		// FormulaVersion stay out of the admin UI for now (they're
		// either tuned by the v2.5 calibrator or set deliberately by
		// `make energy-backfill`). A wider settings page can wire
		// them later without changing this whitelist's intent.
		allowed := map[string]bool{
			"energy.beta":                 true,
			"energy.z_threshold":          true,
			"energy.stress_drain_enabled": true,
		}
		clean := make(map[string]string)
		for k, v := range body {
			if allowed[k] {
				clean[k] = v
			}
		}
		if err := db.SaveSettings(clean); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Recompute through the shared causal chain rather than relying on a
		// future dashboard read to notice the changed EnergyBank settings.
		if refresh := h.mgr.BackfillDatesFor(scope.Schema); refresh != nil {
			refresh(nil)
		}
		jsonResponse(w, clientapi.SettingsUpdateResponse{Status: "ok"})
		return
	}

	cfg := db.GetEnergyConfig()
	jsonResponse(w, clientapi.AdminEnergySettingsResponse{
		Beta:               cfg.Beta,
		ZThreshold:         cfg.ZThreshold,
		StressDrainEnabled: cfg.StressDrainEnabled,
		EffectiveBeta:      cfg.EffectiveBeta(),
		Schema:             scope.Schema,
	})
}

// adminTodayInsightsConfig is the explicit tenant-scoped rollout gate for
// Today insights. B0 remains off until canonical-night coverage is reviewed;
// B1 remains off until its frozen corpus and review artifact pass the stored
// quality gate. A tenant may separately opt into a visibly marked preview.
func (h *Handler) adminTodayInsightsConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	activeAIConfig := scope.DB.GetAIConfig(h.mgr.AIDefaultsFor(r.Context(), scope.Schema))
	if r.Method == http.MethodPost {
		var body map[string]bool
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid JSON: expected object of {key: bool}", http.StatusBadRequest)
			return
		}
		if len(body) == 0 {
			http.Error(w, "body is empty", http.StatusBadRequest)
			return
		}
		b1Approved := storage.TodayInsightsB1ApprovedForConfig(scope.DB, activeAIConfig)
		toSave, err := todayInsightsConfigSettings(body, b1Approved)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, errTodayInsightsB1QualityGateRequired) {
				status = http.StatusConflict
			}
			http.Error(w, err.Error(), status)
			return
		}
		if err := scope.DB.SaveSettings(toSave); err != nil {
			http.Error(w, "save settings: "+err.Error(), http.StatusInternalServerError)
			return
		}
	}
	b1MatchesActiveAI := h.todayInsightsB1QualityGateMatchesActiveAI(scope.DB, scope.Schema, r.Context())
	jsonResponse(w, clientapi.TodayInsightsSettings{
		Schema:    scope.Schema,
		B0Enabled: storage.TodayInsightsB0Enabled(scope.DB),
		B1Enabled: storage.TodayInsightsB1Enabled(scope.DB) && b1MatchesActiveAI,
		Preview:   storage.TodayInsightsB1PreviewEnabled(scope.DB),
		Mode:      storage.TodayInsightsB1NarrativeMode(scope.DB, activeAIConfig),
		Approved:  todayInsightsB1QualityGateApproved(scope.DB),
		Matches:   b1MatchesActiveAI,
	})
}

var errTodayInsightsB1QualityGateRequired = errors.New("B1 cannot be enabled before a passing frozen-corpus quality gate is recorded")

func todayInsightsConfigSettings(body map[string]bool, b1Approved bool) (map[string]string, error) {
	allowed := map[string]bool{
		storage.SettingTodayInsightsB0Enabled:        true,
		storage.SettingTodayInsightsB1Enabled:        true,
		storage.SettingTodayInsightsB1PreviewEnabled: true,
	}
	toSave := make(map[string]string, len(body))
	for key, enabled := range body {
		if !allowed[key] {
			return nil, fmt.Errorf("unknown key %s", key)
		}
		if key == storage.SettingTodayInsightsB1Enabled && enabled && !b1Approved {
			return nil, errTodayInsightsB1QualityGateRequired
		}
		toSave[key] = strconv.FormatBool(enabled)
	}
	return toSave, nil
}

type todayInsightsB1QualityGateRequest = clientapi.TodayInsightsB1QualityGateRequest

// adminTodayInsightsB1QualityGate records a passing review only after the
// server independently revalidates the frozen corpus, checksum and all three
// reviewed runs. It stores release metadata, never the corpus or review prose.
func (h *Handler) adminTodayInsightsB1QualityGate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	var request todayInsightsB1QualityGateRequest
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid JSON quality-gate artifact: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "invalid JSON quality-gate artifact: multiple values", http.StatusBadRequest)
		return
	}
	corpusHash, err := ai.DailyInsightNarrativeCorpusHash(request.Corpus)
	if err != nil {
		http.Error(w, "validate frozen corpus: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	gate, err := ai.CheckDailyInsightNarrativeQualityGate(request.Corpus, corpusHash, request.Evaluation)
	if err != nil {
		http.Error(w, "validate quality-gate review: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	if !gate.Passed {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "B1 frozen-corpus quality gate did not pass", "quality_gate": gate,
		})
		return
	}
	identity := ai.DailyInsightNarrativeSlotCurrentReviewIdentity()
	reasoning, err := storage.TodayInsightsB1QualityGateReasoning(request.Evaluation.Provider, request.Evaluation.Model, request.Evaluation.Reasoning)
	if err != nil {
		http.Error(w, "normalize B1 quality-gate reasoning: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	activeConfig := scope.DB.GetAIConfig(h.mgr.AIDefaultsFor(r.Context(), scope.Schema))
	resolved, err := todayInsightsB1EvaluationMatchesActiveConfig(activeConfig, request.Evaluation, reasoning)
	if err != nil {
		http.Error(w, "quality-gate evaluation does not match the active B1 provider configuration: "+err.Error(), http.StatusUnprocessableEntity)
		return
	}
	approval := storage.TodayInsightsB1QualityGateApproval{
		Version: storage.TodayInsightsB1QualityGateVersion, CorpusHash: corpusHash,
		Provider: request.Evaluation.Provider, Model: request.Evaluation.Model,
		Reasoning: reasoning, MaxOutputTokens: resolved.MaxOutputTokens, PromptRevision: identity.PromptRevision,
		ClaimPacketVersion: identity.ClaimPacketVersion, NarrativeVersion: identity.NarrativeVersion,
		ReviewFingerprint: identity.Fingerprint, ApprovedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := scope.DB.SaveTodayInsightsB1QualityGateApproval(approval); err != nil {
		http.Error(w, "save B1 quality-gate approval: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, clientapi.QualityGateResponse{Schema: scope.Schema, Approval: approval, Gate: gate})
}

func todayInsightsB1EvaluationMatchesActiveConfig(active storage.AIConfig, evaluation ai.DailyInsightNarrativeEvaluationOutput, reasoning string) (ai.ProviderConfig, error) {
	_, resolved, err := storage.ResolveTodayInsightsB1ProviderConfig(active)
	if err != nil {
		return ai.ProviderConfig{}, err
	}
	if evaluation.Provider != active.Provider || evaluation.Model != resolved.Model || reasoning != resolved.ReasoningEffort || evaluation.MaxOutputTokens != resolved.MaxOutputTokens {
		return ai.ProviderConfig{}, errors.New("evaluation provider, model, reasoning or output budget differs from active configuration")
	}
	return resolved, nil
}

func todayInsightsB1QualityGateApproved(db *storage.DB) bool {
	_, approved := storage.TodayInsightsB1QualityGateApprovalFor(db)
	return approved
}

func (h *Handler) todayInsightsB1QualityGateMatchesActiveAI(db *storage.DB, schema string, ctx context.Context) bool {
	return storage.TodayInsightsB1ApprovedForConfig(db, db.GetAIConfig(h.mgr.AIDefaultsFor(ctx, schema)))
}

// adminStressObservability handles GET /api/admin/stress-observability.
// It is deliberately read-only and suitable for admin page load: no
// setting writes, no backfill trigger, no validation cache refresh.
func (h *Handler) adminStressObservability(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	window := 30
	if v := r.URL.Query().Get("window"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 7 || n > 90 {
			http.Error(w, "window must be an integer in [7, 90]", http.StatusBadRequest)
			return
		}
		window = n
	}
	asOf := r.URL.Query().Get("as_of")
	if asOf != "" {
		if _, err := time.Parse("2006-01-02", asOf); err != nil {
			http.Error(w, "as_of must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
	}
	defaults := storage.NotifyConfig{}
	if h.mgr != nil {
		defaults = h.mgr.NotifyDefaultsFor(scope.Schema)
	}
	tz := scope.DB.GetNotifyConfig(defaults).Timezone
	if tz == "" {
		tz = "UTC"
	}
	summary, err := scope.DB.ComputeStressObservabilitySummary(r.Context(), tz, asOf, window)
	if err != nil {
		http.Error(w, "stress-observability: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, summary)
}

// adminStressValidation handles GET /api/admin/stress-validation —
// runs the STRESS_MEASUREMENT.md §4.5 four-channel rubric against
// the tenant's own history and returns the verdict + per-channel
// coefficients.
//
// Query params:
//   - window: rolling window in days (default 30, min 7, max 90)
//   - as_of:  end date YYYY-MM-DD (default today in REPORT_TZ)
//
// Admin-only because the response surface includes raw per-channel
// Pearson coefficients that we don't want to expose to regular
// users (a low r doesn't mean "you're not stressed", it means "the
// formula isn't capturing your physiology" — that's an operator
// concept, not a user-facing one).
//
// Read-only — does NOT flip settings.energy.stress_drain_enabled
// based on the verdict. Per §6 Q3, that flip is a manual operator
// decision after reviewing the rubric output. The endpoint exists
// to surface evidence, not to automate the gate.
func (h *Handler) adminStressValidation(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}

	window := 30
	if v := r.URL.Query().Get("window"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 7 || n > 90 {
			http.Error(w, "window must be an integer in [7, 90]", http.StatusBadRequest)
			return
		}
		window = n
	}
	asOf := r.URL.Query().Get("as_of")
	if asOf != "" {
		if _, err := time.Parse("2006-01-02", asOf); err != nil {
			http.Error(w, "as_of must be YYYY-MM-DD", http.StatusBadRequest)
			return
		}
	}

	// Tenant TZ resolution mirrors the energy backfill handler —
	// settings.timezone if set, env REPORT_TZ default, "UTC"
	// otherwise. Empty string into time.LoadLocation = UTC; safe
	// fallback that produces sane day boundaries even on a fresh
	// install without a configured tenant TZ.
	tz := scope.DB.GetNotifyConfig(h.mgr.NotifyDefaultsFor(scope.Schema)).Timezone
	if tz == "" {
		tz = "UTC"
	}
	report, err := scope.DB.ComputeStressValidationReport(r.Context(), tz, asOf, window)
	if err != nil {
		http.Error(w, "stress-validation: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, report)
}

func (h *Handler) adminAIModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	schema := h.tenantSchema(r)
	aiCfg := h.mgr.AIDefaultsFor(r.Context(), schema)
	var body clientapi.AIModelsRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	body.Provider = strings.TrimSpace(body.Provider)
	provider, err := ai.GetProvider(body.Provider)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	key := strings.TrimSpace(body.APIKey)
	if key == "" {
		key = aiCfg.SettingsFor(body.Provider).APIKey
	}
	if key == "" {
		http.Error(w, body.Provider+" API key not configured", http.StatusBadRequest)
		return
	}
	models, err := provider.ListModels(r.Context(), key)
	if err != nil {
		log.Printf("adminAIModels: provider=%s: %v", body.Provider, err)
		http.Error(w, "provider model discovery failed", http.StatusBadGateway)
		return
	}
	jsonResponse(w, clientapi.AIModelsResponse{Models: models})
}

func (h *Handler) adminTestNotify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	schema := h.tenantSchema(r)
	if target := strings.TrimSpace(r.URL.Query().Get("schema")); target != "" && target != schema {
		if !ctxdb.IsAdminFromContext(r.Context()) {
			http.Error(w, "admin required for schema override", http.StatusForbidden)
			return
		}
		scope, scopeErr := h.resolveAdminTenantScope(r)
		if scopeErr != nil {
			writeStatusError(w, scopeErr)
			return
		}
		schema = scope.Schema
	}
	testNotify := h.mgr.TestNotifyFor(schema)
	if testNotify == nil {
		jsonResponse(w, clientapi.StatusMessage{Status: "error", Message: "Telegram not configured"})
		return
	}
	kind := r.URL.Query().Get("kind")
	if kind != "morning" && kind != "evening" && kind != "connection" {
		kind = "morning"
	}
	if err := testNotify(kind); err != nil {
		if errors.Is(err, notify.ErrTelegramNotificationsDisabled) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(clientapi.StatusMessage{Status: "error", Message: err.Error()})
			return
		}
		jsonResponse(w, clientapi.StatusMessage{Status: "error", Message: err.Error()})
		return
	}
	jsonResponse(w, clientapi.StatusMessage{Status: "ok", Message: "message sent"})
}

func (h *Handler) adminGaps(w http.ResponseWriter, r *http.Request) {
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	gaps, err := scope.DB.GetDataGaps(2, 6)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if gaps == nil {
		gaps = []storage.DataGap{}
	}
	jsonResponse(w, clientapi.MetricGapsResponse{Gaps: gaps})
}

// adminQualityAudit returns a per-metric count of values currently in the
// metric_points table that fall outside the physiological ranges defined in
// internal/health/quality.go, plus this week's quality stats. Diagnostic only
// — does not modify any data.
func (h *Handler) adminQualityAudit(w http.ResponseWriter, r *http.Request) {
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	db := scope.DB
	entries, err := db.AuditImpossibleValues()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if entries == nil {
		entries = []storage.QualityAuditEntry{}
	}
	weekly, _ := db.WeeklyQualityReport(7)
	jsonResponse(w, clientapi.QualityAuditResponse{
		Entries: entries,
		Weekly:  weekly,
	})
}

// adminQualityFix runs MarkExistingImpossible + MarkSuspectPoints. POST only.
// Idempotent: re-running over already-flagged data is a no-op.
func (h *Handler) adminQualityFix(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	db := scope.DB
	changed := false
	defer func() {
		if changed && h.mgr != nil {
			if refresh := h.mgr.BackfillDatesFor(scope.Schema); refresh != nil {
				// Partial quality updates also leave committed historical dirty dates.
				refresh([]string{db.Today()})
			}
		}
	}()
	impossible, err := db.MarkExistingImpossible()
	changed = impossible > 0
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	suspectPerMetric, err := db.MarkSuspectPoints(7, 3)
	for _, n := range suspectPerMetric {
		changed = changed || n > 0
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	suspectTotal := 0
	for _, n := range suspectPerMetric {
		suspectTotal += n
	}
	jsonResponse(w, clientapi.QualityFixResponse{
		ImpossibleFlagged: impossible,
		SuspectFlagged:    suspectTotal,
		PerMetric:         suspectPerMetric,
	})
}

// adminQualityDigest sends the weekly digest immediately as a test. POST only.
// Useful to verify Telegram formatting without waiting for Monday.
func (h *Handler) adminQualityDigest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	db := scope.DB
	cfg := db.GetNotifyConfig(storage.NotifyConfig{})
	if !cfg.HasTelegramCredentials() {
		http.Error(w, "Telegram not configured", http.StatusBadRequest)
		return
	}
	if cfg.TelegramDisabled {
		http.Error(w, notify.ErrTelegramNotificationsDisabled.Error(), http.StatusConflict)
		return
	}
	bot := notify.NewBot(cfg.Token, cfg.ChatID)
	ncfg := notify.Config{
		Token:            cfg.Token,
		ChatID:           cfg.ChatID,
		Lang:             cfg.Lang,
		Timezone:         cfg.Timezone,
		TelegramDisabled: cfg.TelegramDisabled,
	}
	if err := notify.SendWeeklyDigestForce(bot, db, ncfg, 7); err != nil {
		if errors.Is(err, notify.ErrTelegramNotificationsDisabled) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, clientapi.QualityDigestResponse{OK: true})
}

func (h *Handler) adminCheckinCoverage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	days := 14
	if v := strings.TrimSpace(r.URL.Query().Get("days")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 90 {
			http.Error(w, "days must be an integer in [1, 90]", http.StatusBadRequest)
			return
		}
		days = n
	}
	scope, scopeErr := h.resolveAdminTenantScope(r)
	if scopeErr != nil {
		writeStatusError(w, scopeErr)
		return
	}
	if r.Method == http.MethodPost {
		var req clientapi.CoverageUpdateRequest
		const maxBodyBytes = 1024
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		req.EnabledSince = strings.TrimSpace(req.EnabledSince)
		if err := scope.DB.SaveCheckinEnabledSince(req.EnabledSince); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	today := tenantLocalToday(h, scope.DB, scope.Schema)
	coverage, err := scope.DB.GetCheckinCoverage(today, "all", days)
	if err != nil {
		http.Error(w, "checkin coverage: "+err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, coverage)
}

func (h *Handler) adminUsers(w http.ResponseWriter, r *http.Request) {
	if h.reg == nil {
		http.Error(w, "registry not available", http.StatusServiceUnavailable)
		return
	}

	if r.Method == http.MethodPost {
		var req registry.CreateUserReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid JSON", http.StatusBadRequest)
			return
		}
		req.Username = strings.TrimSpace(req.Username)
		req.SchemaName = strings.TrimSpace(req.SchemaName)
		if err := registry.ValidateUsername(req.Username); err != nil {
			jsonError(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.SchemaName != "" {
			if err := registry.ValidateSchemaName(req.SchemaName); err != nil {
				jsonError(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		if h.tenantSetup == nil {
			http.Error(w, "tenant setup unavailable", http.StatusServiceUnavailable)
			return
		}
		user, err := h.tenantSetup.CreateTenant(r.Context(), req)
		if err != nil {
			if registry.IsPasswordTooLong(err) {
				jsonError(w, "password is too long; bcrypt accepts at most 72 bytes", http.StatusBadRequest)
				return
			}
			log.Printf("create tenant %q failed: %v", req.Username, err)
			http.Error(w, "failed to create tenant", http.StatusInternalServerError)
			return
		}
		if h.onTenantCreated != nil {
			h.onTenantCreated(user.SchemaName)
		}
		jsonResponse(w, clientapi.AdminNewUserResponse{Status: "ok", User: *user})
		return
	}

	users, err := h.reg.ListUsers(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Mask password hashes.
	type safeUser = clientapi.AdminUser
	out := make([]safeUser, len(users))
	for i, u := range users {
		out[i] = safeUser{
			Username: u.Username, SchemaName: u.SchemaName, APIKey: maskAPIKey(u.APIKey),
			Email: u.Email, IsAdmin: u.IsAdmin, ProvisioningState: u.ProvisioningState,
			TenantID: u.TenantID.String(), DBRole: u.DBRole, DBCredentialVersion: u.DBCredentialVersion,
		}
	}
	jsonResponse(w, clientapi.AdminUsersResponse{Users: out})
}

func (h *Handler) adminUserAPIKey(w http.ResponseWriter, r *http.Request) {
	if h.reg == nil {
		http.Error(w, "registry not available", http.StatusServiceUnavailable)
		return
	}
	username := strings.TrimSpace(r.PathValue("username"))
	if err := registry.ValidateUsername(username); err != nil {
		jsonError(w, err.Error(), http.StatusBadRequest)
		return
	}
	user, err := h.reg.GetByUsername(r.Context(), username)
	if errors.Is(err, registry.ErrUserNotFound) {
		jsonError(w, "user not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	jsonResponse(w, clientapi.AdminUserKey{
		Username: user.Username,
		APIKey:   user.APIKey,
	})
}

func maskAPIKey(key string) string {
	if len(key) <= 8 {
		return "********"
	}
	return "..." + key[len(key)-8:]
}

func jsonResponse(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func jsonError(w http.ResponseWriter, msg string, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
