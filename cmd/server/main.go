package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	// Embed the IANA timezone database directly in the binary. The
	// build is CGO_ENABLED=0 and the alpine runtime image does not
	// install the `tzdata` package, so without this import every
	// time.LoadLocation("Europe/Belgrade") (and friends) fails with
	// "unknown time zone …" and falls back to UTC. That broke the
	// EnergyBank v2 orchestrator (PR #38) on the first deploy and
	// silently makes report scheduling, morning-cap timing, and
	// energy_snapshots.date all run under UTC across the whole
	// codebase. Adds ~450KB to the binary; cheaper and more portable
	// than installing tzdata into the runtime image.
	_ "time/tzdata"

	"health-receiver/internal/accessauth"
	"health-receiver/internal/ai"
	"health-receiver/internal/apnspush"
	"health-receiver/internal/handler"
	"health-receiver/internal/health"
	"health-receiver/internal/mcpserver"
	"health-receiver/internal/notify"
	"health-receiver/internal/oauth"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
	"health-receiver/internal/ui"
)

func main() {
	prepareCatalogs := flag.Bool("prepare-metric-catalogs", false, "prepare and verify exact catalogs for all active registry tenants, then exit")
	prepareSingleCatalog := flag.Bool("prepare-single-metric-catalog", false, "prepare and verify the single-user DATABASE_URL catalog, then exit")
	flag.Parse()
	if *prepareCatalogs && *prepareSingleCatalog {
		log.Fatal("select one metric catalog preparation mode")
	}
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments")
	}
	isolationCfg, err := tenants.ParseTenantIsolationConfig(os.LookupEnv)
	if err != nil {
		log.Fatalf("invalid tenant database isolation configuration: %v", err)
	}
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" && !isolationCfg.Enabled {
		log.Fatal("DATABASE_URL environment variable is required")
	}
	addr := getEnv("ADDR", ":8080")
	apiKey := os.Getenv("API_KEY")
	uiPassword := os.Getenv("UI_PASSWORD")
	adminEmail := os.Getenv("ADMIN_EMAIL")
	trustFwdAuth := os.Getenv("TRUST_FORWARD_AUTH") == "true" || os.Getenv("TRUST_FWD_AUTH") == "true"
	trustedFwdAuthNets := mustParseForwardAuthConfig(trustFwdAuth)
	baseURL := getEnv("BASE_URL", "http://localhost"+addr)
	mcpOAuth, err := oauth.ConfigFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("invalid MCP OAuth configuration: %v", err)
	}
	accessConfig, err := accessauth.ParseConfig(os.LookupEnv)
	if err != nil {
		log.Fatalf("invalid browser authentication configuration: %v", err)
	}
	var accessVerifier *accessauth.Verifier
	if accessConfig != nil {
		accessVerifier, err = accessauth.NewVerifier(accessConfig)
		if err != nil {
			log.Fatalf("configure Cloudflare Access: %v", err)
		}
	}
	mcpAccessConfig, err := mcpserver.ParseAccessConfig(os.LookupEnv)
	if err != nil {
		log.Fatalf("invalid MCP Access configuration: %v", err)
	}
	if err := validateMCPAccessAudience(mcpAccessConfig, accessConfig); err != nil {
		log.Fatalf("invalid MCP Access configuration: %v", err)
	}
	var mcpAccessVerifier mcpserver.AccessAssertionVerifier
	if mcpAccessConfig.Enabled {
		mcpAccessVerifier, err = mcpserver.NewAccessVerifier(mcpAccessConfig)
		if err != nil {
			log.Fatalf("configure MCP Access transport: %v", err)
		}
	}

	// Env-level defaults for the first/only tenant.
	envNotifyDefaults := storage.NotifyConfig{
		Token:                os.Getenv("TELEGRAM_TOKEN"),
		ChatID:               os.Getenv("TELEGRAM_CHAT_ID"),
		Lang:                 getEnv("REPORT_LANG", "en"),
		Timezone:             getEnv("REPORT_TZ", ""),
		MorningWeekdayHour:   getEnvInt("REPORT_MORNING_WEEKDAY", 8),
		MorningWeekendHour:   getEnvInt("REPORT_MORNING_WEEKEND", 9),
		EveningWeekdayHour:   getEnvInt("REPORT_EVENING_WEEKDAY", 20),
		EveningWeekendHour:   getEnvInt("REPORT_EVENING_WEEKEND", 21),
		TelegramRichMessages: getEnvBool("TELEGRAM_RICH_MESSAGES", false),
		MorningCapHour:       getEnvInt("REPORT_MORNING_CAP", 0),
	}
	envAIDefaults := storage.AIConfig{
		Provider: getEnv("AI_PROVIDER", ai.ProviderGemini),
		Providers: map[string]storage.AIProviderSettings{
			ai.ProviderGemini: {
				APIKey: os.Getenv("GEMINI_API_KEY"),
				Model:  getEnv("GEMINI_MODEL", "gemini-2.5-flash"),
			},
			ai.ProviderOpenAI: {
				APIKey:          os.Getenv("OPENAI_API_KEY"),
				Model:           getEnv("OPENAI_MODEL", "gpt-5.6-luna"),
				ReasoningEffort: getEnv("OPENAI_REASONING_EFFORT", "none"),
			},
		},
		MaxOutputTokens: getEnvInt("AI_MAX_OUTPUT_TOKENS", getEnvInt("GEMINI_MAX_TOKENS", ai.DefaultMaxOutputTokens)),
	}

	// HR zones for /health/workouts time-in-zone computation. Optional —
	// when unset, hr_z*_sec columns stay NULL and ingest still succeeds.
	hrZones, err := health.ParseHRZones(os.Getenv("HEALTH_HR_ZONES_BPM"))
	if err != nil {
		log.Printf("HEALTH_HR_ZONES_BPM: %v (workouts will ingest without zone breakdown)", err)
	}

	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()
	if *prepareSingleCatalog {
		if isolationCfg.Enabled || accessConfig != nil {
			log.Fatal("single-user catalog preparation is unavailable with tenant isolation or Cloudflare browser authentication")
		}
		if err := prepareSingleMetricCatalog(ctx, dbURL); err != nil {
			log.Fatalf("single-user metric catalog preparation failed: %v", err)
		}
		log.Print("metric catalog preparation verified the single-user catalog")
		return
	}

	// --- Registry ---
	registryDSN := dbURL
	if isolationCfg.Enabled {
		registryDSN = isolationCfg.RegistryDSN
	}
	var reg *registry.Registry
	if isolationCfg.Enabled {
		reg, err = registry.NewWithExpectedIdentity(ctx, registryDSN, tenants.DatabaseRegistryRole)
	} else {
		reg, err = registry.New(ctx, registryDSN)
	}
	if err != nil {
		log.Fatalf("init registry: %v", err)
	}
	defer reg.Close()

	var mgr *tenants.Manager
	if isolationCfg.Enabled {
		mgr, err = tenants.NewIsolated(reg, isolationCfg.TenantDSNBase, isolationCfg.Credentials)
		if err != nil {
			log.Fatalf("init restricted tenant pool manager: %v", err)
		}
	} else {
		mgr = tenants.New(reg, dbURL)
	}
	defer mgr.Close()
	if *prepareCatalogs {
		count, err := prepareMetricCatalogs(ctx, mgr, reg)
		if err != nil {
			log.Fatalf("metric catalog preparation stopped after %d tenant(s): %v", count, err)
		}
		log.Printf("metric catalog preparation verified %d active tenant(s)", count)
		return
	}

	apnsConfig, apnsErr := apnspush.LoadTransportFromEnv()
	if apnsErr != nil {
		log.Printf("apns: configuration invalid; APNs push disabled: %v", apnsErr)
	}
	if apnsConfig != nil {
		defer apnsConfig.CloseIdleConnections()
		if apnsConfig.Mode == apnspush.TransportModeRelay {
			log.Printf("apns: APNs Relay configured (url=%s topic=%s)", apnsConfig.RelayURL, apnsConfig.EffectiveTopic())
		} else {
			log.Printf("apns: Direct APNs configured (topic=%s)", apnsConfig.EffectiveTopic())
		}
	}

	// Attempt to create health_registry schema and users table.
	schemaErr := reg.EnsureSchema(ctx)
	if schemaErr != nil {
		if accessConfig != nil {
			log.Fatalf("Cloudflare browser auth requires the multi-user registry; single-user fallback is unsupported: %v", schemaErr)
		}
		if isolationCfg.Enabled {
			log.Fatalf("ensure registry schema in tenant isolation mode: %v", schemaErr)
		}
		log.Printf("⚠️  MULTI-USER SETUP REQUIRED")
		log.Printf("    %v", schemaErr)
		log.Printf("    After running that SQL, restart the server.")
		log.Printf("    Falling back to single-user mode using API_KEY / UI_PASSWORD env vars.")

		// Fall back to single-user mode: use the DATABASE_URL schema directly.
		legacyDB, err := storage.New(ctx, dbURL)
		if err != nil {
			log.Fatalf("init db: %v", err)
		}
		legacyDB.EnsureIndexes()
		legacyDB.EnsureAIBriefingsTable()
		legacyDB.EnsureAIBriefingBlocksTable()
		// Sleep insight and balance tables are part of the tenant schema
		// contract. They must be created together by the explicit stopped-service
		// migration, not as a partial side effect of a legacy server restart.
		// Otherwise an old contract marker can coexist with only the Phase A
		// tables, leaving the next release in an un-auditable halfway state.
		legacyDB.EnsureEnergySnapshotsTable()
		legacyDB.EnsureReadinessRedesignTables()
		legacyDB.EnsureSubjectiveCheckinsTable()
		legacyDB.EnsureContextPromptInteractionsTable()
		legacyDB.EnsureDerivedMetricsTables()
		legacyDB.EnsureAuthSessionsTable()
		if err := legacyDB.VerifyProvisionedSchema(); err != nil {
			log.Fatalf("legacy startup schema gate: %v", err)
		}

		passwordHash := ""
		if uiPassword != "" {
			passwordHash, err = registry.HashPassword(uiPassword)
			if err != nil {
				log.Fatalf("hash UI_PASSWORD: %v", err)
			}
		}
		if err := mgr.SetLegacyMode(legacyDB, apiKey, passwordHash); err != nil {
			legacyDB.Close()
			log.Fatalf("configure legacy tenant manager: %v", err)
		}

		runSingleTenant(ctx, addr, baseURL, trustFwdAuth, trustedFwdAuthNets, apiKey, mgr, nil, mcpOAuth, mcpAccessConfig, mcpAccessVerifier,
			legacyDB, "health", envNotifyDefaults, envAIDefaults, hrZones, apnsConfig)
		return
	}
	if accessConfig != nil && reg.IsEmpty(ctx) {
		log.Fatal("Cloudflare browser auth requires existing active registry accounts; bootstrap and setup are disabled in this mode")
	}
	var tenantSetup tenants.TenantSetup
	if isolationCfg.Enabled {
		provisioner, err := tenants.NewProvisioner(ctx, isolationCfg.AdminDSN, isolationCfg.TenantDSNBase, isolationCfg.Credentials, reg)
		if err != nil {
			log.Fatalf("init tenant provisioner: %v", err)
		}
		defer provisioner.Close()
		if err := provisioner.ReconcileNonterminal(ctx); err != nil {
			log.Fatalf("reconcile tenant provisioning: %v", err)
		}
		tenantSetup = provisioner
	} else {
		legacySetup := tenants.NewLegacySetup(reg, dbURL)
		if err := legacySetup.ReconcileNonterminal(ctx); err != nil {
			log.Fatalf("reconcile legacy tenant setup: %v", err)
		}
		tenantSetup = legacySetup
	}

	// Seed admin from env vars when the registry is empty and credentials are configured.
	// Covers two cases:
	//   1. Upgrade from single-user mode (health.metric_points exists, no users yet)
	//   2. Fresh install with credentials pre-set in .env / docker-compose environment
	// When neither API_KEY nor UI_PASSWORD is set, the setup wizard handles first-run.
	if shouldSeedBootstrapAdmin(reg.IsEmpty(ctx), accessConfig != nil, apiKey != "", uiPassword != "") {
		log.Println("Registry empty — seeding admin user from API_KEY / UI_PASSWORD env vars…")
		req, generatedPassword, err := bootstrapAdminRequest(apiKey, uiPassword, adminEmail)
		if err != nil {
			log.Fatalf("prepare bootstrap admin: %v", err)
		}
		if generatedPassword {
			log.Println("UI_PASSWORD is empty; UI password login remains unavailable while API_KEY access is preserved")
		}
		if _, err := tenantSetup.CreateFirstTenant(ctx, req); err != nil {
			log.Printf("seed admin: %v", err)
		} else {
			log.Printf("Admin user created (username: admin, schema: %s)", req.SchemaName)
		}
	}

	// Load all registered users and initialise their DB pools.
	users, err := reg.ListActiveUsers(ctx)
	if err != nil {
		log.Fatalf("list users: %v", err)
	}
	if accessConfig != nil {
		if len(users) == 0 {
			log.Fatal("Cloudflare browser auth requires at least one active registry user")
		}
		for _, username := range accessConfig.UserMap {
			if _, err := reg.GetByUsername(ctx, username); err != nil {
				log.Fatalf("Cloudflare browser auth user mapping references no active registry user")
			}
		}
	}

	// One-time backfill of installation-wide Gemini config for installs
	// that pre-date PR #16 (where AI settings were per-tenant). When the
	// global table is empty but an admin tenant already has gemini_* rows,
	// copy them up so non-admin tenants inherit.
	if err := migrateGlobalAIIfNeeded(ctx, reg, mgr, users); err != nil {
		log.Printf("global AI migration: %v", err)
	}

	// The derived-state coordinator is shared across every tenant. It gives
	// Today one causal refresh chain instead of racing cache, Energy, and AI
	// workers independently.
	energyV2 := storage.NewEnergyV2Orchestrator()
	todayDerived := storage.NewTodayDerivedStateCoordinator(energyV2)
	startupBackfills := newStartupBackfillQueue(ctx, 5*time.Second)

	for _, u := range users {
		db, err := mgr.GetOrCreate(ctx, u.SchemaName)
		if err != nil {
			log.Fatalf("open startup pool for %s: %v", u.SchemaName, err)
		}
		if err := db.EnsureSchemaContract(); err != nil {
			log.Fatalf("startup schema gate for %s: %v", u.SchemaName, err)
		}
		if err := mgr.VerifyTenantContract(ctx, u.SchemaName, db); err != nil {
			log.Fatalf("startup tenant contract gate for %s: %v", u.SchemaName, err)
		}
		startTenant(ctx, mgr, reg, db, u.SchemaName, envNotifyDefaults, envAIDefaults, baseURL, todayDerived, startupBackfills, apnsConfig)
	}

	if len(users) == 0 {
		log.Println("No users registered. Visit /setup to create your account.")
	}

	stopCatalogs := startMetricCatalogWorker(ctx, mgr, reg)
	defer stopCatalogs()

	mux := http.NewServeMux()

	onNewData := func(db *storage.DB, dates []string, cacheReady bool) {
		// The tenant schema is encoded in the DB pool's search_path.
		// We rely on the manager to find the right backfill scheduler.
		for schema, tdb := range mgr.AllDBs() {
			if tdb == db {
				refresh := mgr.IngestRefreshFor(schema)
				if refresh == nil {
					if backfill := mgr.BackfillDatesFor(schema); backfill != nil {
						refresh = func(dates []string, _ bool) { backfill(dates) }
					}
				}
				dispatchIngestRefresh(dates, cacheReady, refresh, mgr.MorningTriggerFor(schema))
				break
			}
		}
	}

	ingestHandler := handler.New(mgr, onNewData, hrZones)
	drainIngest := registerHealthIngest(ctx, mux, mgr, ingestHandler, os.Getenv("HEALTH_SLEEP_V2_ENABLED") == "1")

	uiHandler := ui.New(mgr, reg, trustFwdAuth)
	if accessConfig != nil {
		uiHandler.ConfigureCloudflareAccess(accessVerifier, accessConfig.Origin)
	}
	uiHandler.SetTenantSetup(tenantSetup)
	uiHandler.SetTrustedForwardAuthNetworkList(trustedFwdAuthNets)
	uiHandler.SetSetupToken(strings.TrimSpace(os.Getenv("SETUP_TOKEN")))
	uiHandler.ConfigureWebhook(notify.NewTelegramWebhookRegistrar(), baseURL)
	uiHandler.ConfigureAPNsTransport(apnsConfig)
	uiHandler.OnTenantCreated(func(schema string) {
		db, err := mgr.GetOrCreate(ctx, schema)
		if err != nil {
			log.Printf("onTenantCreated: open pool for %s: %v", schema, err)
			return
		}
		if err := db.EnsureSchemaContract(); err != nil {
			log.Printf("new tenant schema gate for %s: %v", schema, err)
			return
		}
		if err := mgr.VerifyTenantContract(ctx, schema, db); err != nil {
			log.Printf("new tenant contract gate for %s: %v", schema, err)
			return
		}
		startTenant(ctx, mgr, reg, db, schema, envNotifyDefaults, envAIDefaults, baseURL, todayDerived, startupBackfills, apnsConfig)
	})
	uiHandler.Register(mux)
	mcpserver.RegisterAccess(mux, mgr, mcpAccessConfig, mcpAccessVerifier)
	if err := mcpserver.Register(mux, mgr, mcpOAuth); err != nil {
		log.Fatalf("register MCP: %v", err)
	}

	registerCheckinWebhook(mux, mgr, reg, envNotifyDefaults, baseURL, func(_ *storage.DB, schema string) {
		if refresh := mgr.BackfillDatesFor(schema); refresh != nil {
			refresh(nil)
		}
	})
	registerOperationalEndpoints(mux, mgr, len(users))

	// Crash-recovery: any webhook_status rows still in `pending` were
	// left there by a previous process that died (kill -9 / OOM /
	// container restart) before the registrar goroutine could
	// finalise. Transition those to failed:restart_interrupted so the
	// operator sees a clear badge + Retry button. Best-effort —
	// malformed rows are left untouched and logged; we never crash
	// startup on bad data.
	if reg != nil {
		if reset, skipped, err := reg.ResetPendingOnStartup(ctx); err != nil {
			log.Printf("webhook recovery: %v (continuing)", err)
		} else {
			log.Printf("webhook recovery: reset=%d skipped=%d", reset, skipped)
		}
	}

	logged := mcpserver.ProtectAccessPathEquivalents(logRequests(mux))

	log.Printf("listening on %s (multi-user mode, %d user(s))", addr, len(users))
	log.Printf("MCP endpoint: %s/mcp", baseURL)
	if err := serveHTTP(ctx, addr, logged, drainIngest, startupBackfills.Start); err != nil {
		log.Fatalf("server: %v", err)
	}
}

func validateMCPAccessAudience(access *mcpserver.AccessConfig, browser *accessauth.Config) error {
	if access != nil && access.Enabled && browser != nil && access.Audience == browser.Audience {
		return errors.New("MCP_ACCESS_AUD must differ from the browser Cloudflare Access audience")
	}
	return nil
}

func shouldSeedBootstrapAdmin(registryEmpty, cloudflareAccess, hasAPIKey, hasPassword bool) bool {
	return registryEmpty && !cloudflareAccess && (hasAPIKey || hasPassword)
}

// runSingleTenant runs the server in legacy single-user mode.
// Keep missing credentials represented as a nil transport at the lifecycle boundary.
func configuredAPNSTransport(sender *apnspush.Sender) apnspush.TransportSender {
	if sender == nil {
		return nil
	}
	return sender
}

func runSingleTenant(ctx context.Context, addr, baseURL string, trustFwdAuth bool, trustedFwdAuthNets []*net.IPNet, apiKey string,
	mgr *tenants.Manager, reg *registry.Registry, mcpOAuth *oauth.Config,
	accessConfig *mcpserver.AccessConfig, accessVerifier mcpserver.AccessAssertionVerifier,
	db *storage.DB, schema string,
	notifyDefaults storage.NotifyConfig, aiDefaults storage.AIConfig, hrZones health.HRZones, apnsConfig *apnspush.TransportConfig) {

	apnsTransport := apnsConfig.Sender()
	var morningSendMu, checkinSendMu sync.Mutex
	maybeFireMorningReport := makeMorningTrigger(ctx, db, &morningSendMu, mgr, reg, schema, notifyDefaults, apnsTransport)
	energyV2 := storage.NewEnergyV2Orchestrator()
	todayDerived := storage.NewTodayDerivedStateCoordinator(energyV2)
	refreshDatesFn := makeTodayDerivedStateRefresh(ctx, db, schema, notifyDefaults, todayDerived, func() storage.AIConfig {
		return db.GetAIConfig(aiDefaults)
	})
	backfillDatesFn := func(dates []string) { refreshDatesFn(dates, false) }
	startupBackfills := newStartupBackfillQueue(ctx, 5*time.Second)
	enqueueStartupCacheRefresh(startupBackfills, db, schema, notifyDefaults, refreshDatesFn, todayDerived)
	onNewData := func(_ *storage.DB, dates []string, cacheReady bool) {
		dispatchIngestRefresh(dates, cacheReady, refreshDatesFn, maybeFireMorningReport)
	}

	backfillFn := makeBackfillFn(db, backfillDatesFn)
	testNotifyFn := makeTestNotifyFn(db, mgr, schema, notifyDefaults)

	mgr.RegisterCallbacks(schema, tenants.TenantCallbacks{
		Backfill:       backfillFn,
		BackfillDates:  backfillDatesFn,
		IngestRefresh:  refreshDatesFn,
		MorningSendMu:  &morningSendMu,
		CheckinSendMu:  &checkinSendMu,
		TestNotify:     testNotifyFn,
		NotifyDefaults: notifyDefaults,
		AIDefaults:     aiDefaults,
	})

	go runReportScheduler(ctx, db, mgr, reg, schema, notifyDefaults, baseURL, func() {
		backfillDatesFn([]string{db.Today()})
	}, apnsTransport)
	go runMorningLifecycle(ctx, db, mgr, reg, schema, notifyDefaults, apnsTransport)
	go runAIInsightLifecycle(ctx, db, mgr, schema, notifyDefaults)
	go runDaytimeLifecycle(ctx, db, notifyDefaults, baseURL)
	go runDailyQualityScan(db, schema, notifyDefaults, backfillDatesFn)
	go runCompletedNightSleepCoordinator(ctx, db, schema)

	stopCatalogs := startMetricCatalogWorker(ctx, mgr, reg)
	defer stopCatalogs()

	mux := http.NewServeMux()
	ingestHandler := handler.New(mgr, onNewData, hrZones)
	drainIngest := registerHealthIngest(ctx, mux, mgr, ingestHandler, os.Getenv("HEALTH_SLEEP_V2_ENABLED") == "1")
	legacyUI := ui.New(mgr, reg, trustFwdAuth)
	legacyUI.SetTrustedForwardAuthNetworkList(trustedFwdAuthNets)
	legacyUI.ConfigureWebhook(notify.NewTelegramWebhookRegistrar(), baseURL)
	legacyUI.ConfigureAPNsTransport(apnsConfig)
	legacyUI.Register(mux)
	mcpserver.RegisterAccess(mux, mgr, accessConfig, accessVerifier)
	if err := mcpserver.Register(mux, mgr, mcpOAuth); err != nil {
		log.Fatalf("register MCP: %v", err)
	}
	registerCheckinWebhook(mux, mgr, reg, notifyDefaults, baseURL, func(_ *storage.DB, schema string) {
		if refresh := mgr.BackfillDatesFor(schema); refresh != nil {
			refresh(nil)
		}
	})
	registerOperationalEndpoints(mux, mgr, 1)

	// Crash-recovery (legacy path mirrors multi-tenant — see main()).
	if reg != nil {
		if reset, skipped, err := reg.ResetPendingOnStartup(ctx); err != nil {
			log.Printf("webhook recovery: %v (continuing)", err)
		} else {
			log.Printf("webhook recovery: reset=%d skipped=%d", reset, skipped)
		}
	}

	logged := mcpserver.ProtectAccessPathEquivalents(logRequests(mux))

	log.Printf("listening on %s (single-user legacy mode)", addr)
	log.Printf("MCP endpoint: %s/mcp", baseURL)
	if err := serveHTTP(ctx, addr, logged, drainIngest, startupBackfills.Start); err != nil {
		log.Fatalf("server: %v", err)
	}
}

func registerOperationalEndpoints(mux *http.ServeMux, mgr *tenants.Manager, expectedTenants int) {
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if len(mgr.ActiveDBs(r.Context())) < expectedTenants {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ready"}`))
	})
}

func bootstrapAdminRequest(apiKey, uiPassword, email string) (registry.CreateUserReq, bool, error) {
	generated := false
	if uiPassword == "" {
		secret := make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			return registry.CreateUserReq{}, false, fmt.Errorf("generate disabled UI credential: %w", err)
		}
		uiPassword = base64.RawURLEncoding.EncodeToString(secret)
		generated = true
	}
	return registry.CreateUserReq{
		Username: "admin", SchemaName: "health", Password: uiPassword,
		Email: email, IsAdmin: true, InitialAPIKey: apiKey,
	}, generated, nil
}

func serveHTTP(ctx context.Context, addr string, handler http.Handler, drain func(context.Context) error, onListening func()) error {
	server := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		// Imports may stream multi-gigabyte Apple exports. Keep a finite
		// connection deadline without regressing that supported workflow.
		ReadTimeout:    30 * time.Minute,
		WriteTimeout:   30 * time.Minute,
		IdleTimeout:    2 * time.Minute,
		MaxHeaderBytes: 1 << 20,
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() { errCh <- server.Serve(listener) }()
	if onListening != nil {
		onListening()
	}
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	shutdownErr := server.Shutdown(shutdownCtx)
	cancel()
	if shutdownErr != nil {
		shutdownErr = errors.Join(shutdownErr, server.Close())
	}
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelDrain()
	drainErr := drain(drainCtx)
	return errors.Join(shutdownErr, drainErr)
}

// startTenant launches the report scheduler for one tenant and runs a one-shot
// startup cache refresh. baseURL is plumbed through to the scheduler so
// the EnergyBank-backfill onboarding nudge can embed a clickable
// link back to the tenant's /settings page.
func startTenant(ctx context.Context, mgr *tenants.Manager, reg *registry.Registry, db *storage.DB, schema string,
	notifyDefaults storage.NotifyConfig, aiDefaults storage.AIConfig, baseURL string, todayDerived *storage.TodayDerivedStateCoordinator,
	startupBackfills *startupBackfillQueue, apnsConfig *apnspush.TransportConfig) {
	refreshDatesFn := makeTodayDerivedStateRefresh(ctx, db, schema, notifyDefaults, todayDerived, func() storage.AIConfig {
		// Resolve installation defaults when the queued refresh actually runs.
		return db.GetAIConfig(mgr.AIDefaultsFor(ctx, schema))
	})
	backfillDatesFn := func(dates []string) { refreshDatesFn(dates, false) }

	enqueueStartupCacheRefresh(startupBackfills, db, schema, notifyDefaults, refreshDatesFn, todayDerived)

	apnsTransport := apnsConfig.Sender()
	var morningSendMu, checkinSendMu sync.Mutex
	maybeFireMorningReport := makeMorningTrigger(ctx, db, &morningSendMu, mgr, reg, schema, notifyDefaults, apnsTransport)

	backfillFn := makeBackfillFn(db, backfillDatesFn)
	testNotifyFn := makeTestNotifyFn(db, mgr, schema, notifyDefaults)

	mgr.RegisterCallbacks(schema, tenants.TenantCallbacks{
		Backfill:       backfillFn,
		BackfillDates:  backfillDatesFn,
		IngestRefresh:  refreshDatesFn,
		MorningTrigger: maybeFireMorningReport,
		MorningSendMu:  &morningSendMu,
		CheckinSendMu:  &checkinSendMu,
		TestNotify:     testNotifyFn,
		NotifyDefaults: notifyDefaults,
		AIDefaults:     aiDefaults,
	})

	go runReportScheduler(ctx, db, mgr, reg, schema, notifyDefaults, baseURL, func() {
		backfillDatesFn([]string{db.Today()})
	}, apnsTransport)
	go runMorningLifecycle(ctx, db, mgr, reg, schema, notifyDefaults, apnsTransport)
	go runAIInsightLifecycle(ctx, db, mgr, schema, notifyDefaults)
	go runDaytimeLifecycle(ctx, db, notifyDefaults, baseURL)
	go runDailyQualityScan(db, schema, notifyDefaults, backfillDatesFn)
	go runCompletedNightSleepCoordinator(ctx, db, schema)
}

type startupBackfillTask struct {
	schema string
	run    func()
}

// startupBackfillQueue prevents every tenant pool from rebuilding cache state
// at once after a process restart. The initial grace period lets the HTTP
// listener become ready first; tenants provisioned later join the same worker
// without another delay.
type startupBackfillQueue struct {
	ctx          context.Context
	initialDelay time.Duration
	mu           sync.Mutex
	pending      []startupBackfillTask
	wake         chan struct{}
	startOnce    sync.Once
}

func newStartupBackfillQueue(ctx context.Context, initialDelay time.Duration) *startupBackfillQueue {
	q := &startupBackfillQueue{
		ctx:          ctx,
		initialDelay: initialDelay,
		wake:         make(chan struct{}, 1),
	}
	return q
}

func (q *startupBackfillQueue) Start() {
	q.startOnce.Do(func() {
		go func() {
			if q.initialDelay > 0 {
				timer := time.NewTimer(q.initialDelay)
				defer timer.Stop()
				select {
				case <-q.ctx.Done():
					return
				case <-timer.C:
				}
			}
			for {
				task, ok := q.next()
				if !ok {
					select {
					case <-q.ctx.Done():
						return
					case <-q.wake:
						continue
					}
				}
				select {
				case <-q.ctx.Done():
					return
				default:
				}
				started := time.Now()
				log.Printf("[%s] startup cache refresh: started", task.schema)
				task.run()
				log.Printf("[%s] startup cache refresh: finished in %s", task.schema, time.Since(started).Round(time.Millisecond))
			}
		}()
	})
}

func (q *startupBackfillQueue) Enqueue(schema string, run func()) {
	select {
	case <-q.ctx.Done():
		return
	default:
	}
	q.mu.Lock()
	q.pending = append(q.pending, startupBackfillTask{schema: schema, run: run})
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *startupBackfillQueue) next() (startupBackfillTask, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return startupBackfillTask{}, false
	}
	task := q.pending[0]
	q.pending[0] = startupBackfillTask{}
	q.pending = q.pending[1:]
	return task, true
}

func enqueueStartupCacheRefresh(queue *startupBackfillQueue, db *storage.DB, schema string,
	notifyDefaults storage.NotifyConfig, refreshToday func([]string, bool), coordinator *storage.TodayDerivedStateCoordinator) {
	var run func()
	run = func() {
		err := runStartupCacheMaintenance(queue.ctx, db, notifyDefaults, schema, func(dates []string) error {
			// The runner passes no dates: this only wakes the coordinator, which
			// captures the durable dirty journal itself.
			refreshToday(dates, len(dates) == 0)
			waitCtx, cancel := context.WithTimeout(queue.ctx, 30*time.Second)
			defer cancel()
			return coordinator.WaitForIdle(waitCtx, db)
		})
		if err != nil {
			log.Printf("[%s] startup cache maintenance: incomplete: %v", schema, err)
			go func() {
				timer := time.NewTimer(time.Minute)
				defer timer.Stop()
				select {
				case <-queue.ctx.Done():
				case <-timer.C:
					queue.Enqueue(schema, run)
				}
			}()
			return
		}
		if err := db.ReconcileRecentCompletedNightSleep(queue.ctx, time.Now()); err != nil {
			log.Printf("[%s] startup completed-night reconciliation: %v", schema, err)
		}
	}
	queue.Enqueue(schema, run)
}

// makeBackfillFn returns the admin/import callback that recomputes caches.
// Per-POST cache work is now inline (storage.UpsertRecentCache + readiness
// recompute), so this is only invoked from the admin UI button or post-import.
// Once the broad rebuild completes, the coordinator refreshes today's
// derived state in the same causal order as ingest.
func makeBackfillFn(db *storage.DB, refreshToday func([]string)) func(bool) {
	var forceRunning, incrRunning int32
	return func(force bool) {
		if !force {
			if !atomic.CompareAndSwapInt32(&incrRunning, 0, 1) {
				log.Println("incremental backfill already running, skipping")
				return
			}
			go func() {
				defer atomic.StoreInt32(&incrRunning, 0)
				log.Println("incremental backfill: starting…")
				if err := db.RunIncrementalBackfill(); err != nil {
					log.Printf("incremental backfill: failed: %v", err)
					return
				}
				if refreshToday != nil {
					refreshToday([]string{db.Today()})
				}
				log.Println("incremental backfill: done")
			}()
			return
		}
		if !atomic.CompareAndSwapInt32(&forceRunning, 0, 1) {
			log.Println("force backfill already running, skipping")
			return
		}
		go func() {
			defer atomic.StoreInt32(&forceRunning, 0)
			log.Println("force backfill: starting full rebuild…")
			if err := runCacheBackfill(db, true); err != nil {
				log.Printf("force backfill: failed: %v", err)
				return
			}
			if refreshToday != nil {
				refreshToday([]string{db.Today()})
			}
			log.Println("force backfill: done")
		}()
	}
}

// runCacheBackfill keeps broad cache rebuild callers from continuing with
// stale derived state after either aggregation or readiness recomputation.
func runCacheBackfill(db *storage.DB, force bool) error {
	if err := db.BackfillAggregates(force); err != nil {
		return fmt.Errorf("backfill aggregates: %w", err)
	}
	if err := db.BackfillScores(force); err != nil {
		return fmt.Errorf("backfill scores: %w", err)
	}
	return nil
}

// tenantTZOrUTC resolves the tenant's report timezone, falling back to
// "UTC" (and warning once on first observation) when neither the
// tenant's settings nor envNotifyDefaults supply one. The fallback
// keeps EnergyBank v2 functional on tenants that haven't configured a
// TZ yet — running under UTC is a defensible default — while the
// warning surfaces the misconfiguration so an operator can fix it.
//
// Used at the EnergyBank v2 trigger boundary in onNewData. Both
// downstream consumers (ComputeBankForToday and UpsertEnergySnapshot)
// call time.LoadLocation, which silently coerces "" to UTC; the
// boundary normalisation here makes that coercion explicit and
// auditable rather than implicit.
var tenantTZWarned sync.Map // schema → struct{}, "warned about empty TZ already"

// tzSettingReader is the strict settings read the timezone resolution needs.
type tzSettingReader interface {
	GetSettingStrict(key string) (string, error)
}

// tenantTZStrict resolves the report timezone like tenantTZOrUTC, but a failed
// settings read is returned instead of silently becoming the default: a
// caller that makes date-sensitive decisions (cache maintenance absorption, the
// historical repair window) must not run on a wrong zone. An absent or empty
// setting still falls back to the configured default, then to UTC.
//
// unset reports that neither the setting nor the default supplied a zone. The
// returned zone is then "UTC" for the writers, as tenantTZOrUTC does, but date
// decisions must use the process location like tenantLocalNow (see
// repairWindowNow) and must not trust "UTC" as the tenant's today.
func tenantTZStrict(db tzSettingReader, defaults storage.NotifyConfig, schema string) (tz string, unset bool, err error) {
	tz, err = db.GetSettingStrict("timezone")
	if err != nil {
		return "", false, fmt.Errorf("read timezone setting: %w", err)
	}
	if tz == "" {
		tz = defaults.Timezone
	}
	if tz != "" {
		return tz, false, nil
	}
	if _, loaded := tenantTZWarned.LoadOrStore(schema, struct{}{}); !loaded {
		log.Printf("[ENERGY_V2] schema=%s timezone unset (no settings.timezone, no REPORT_TZ env) — falling back to UTC", schema)
	}
	return "UTC", true, nil
}

// startupMaintenanceDB is what one startup maintenance attempt needs.
type startupMaintenanceDB interface {
	tzSettingReader
	RunCacheMaintenance(ctx context.Context, tz string, finish func([]string) error, opts ...storage.MaintenanceOption) error
}

// runStartupCacheMaintenance resolves the timezone strictly before it starts:
// a settings read error is returned (the caller's requeue retries) and no
// maintenance runs on a possibly wrong zone.
func runStartupCacheMaintenance(ctx context.Context, db startupMaintenanceDB, defaults storage.NotifyConfig, schema string, finish func([]string) error) error {
	tz, unset, err := tenantTZStrict(db, defaults, schema)
	if err != nil {
		return err
	}
	if unset {
		// "UTC" is only a stand-in: absorption would judge today in UTC while
		// the repair stages use the process location. Leave every generation to
		// the coordinator instead of approximating.
		return db.RunCacheMaintenance(ctx, tz, finish, storage.WithoutAbsorption())
	}
	return db.RunCacheMaintenance(ctx, tz, finish)
}

// repairWindowNow is the tenant-local "now" for the historical repair window,
// from a strictly read timezone; an unset or unknown zone uses the process
// location as tenantLocalNow always did.
func repairWindowNow(tz string, unset bool) time.Time {
	if !unset {
		if l, err := time.LoadLocation(tz); err == nil && tz != "" {
			return repairClock().In(l)
		}
	}
	return repairClock().In(time.Local)
}

// repairClock is the wall clock for the repair window; tests replace it.
var repairClock = time.Now

// tenantRepairWindow resolves the zone passed to the repair writers and the
// "now" that bounds the repair window. With the zone unset the writers get
// "UTC" as before, and the cutoff is the process-local date.
func tenantRepairWindow(db tzSettingReader, defaults storage.NotifyConfig, schema string) (string, time.Time, error) {
	tz, unset, err := tenantTZStrict(db, defaults, schema)
	if err != nil {
		return "", time.Time{}, err
	}
	return tz, repairWindowNow(tz, unset), nil
}

func tenantTZOrUTC(db *storage.DB, defaults storage.NotifyConfig, schema string) string {
	tz := db.GetNotifyConfig(defaults).Timezone
	if tz != "" {
		return tz
	}
	if _, loaded := tenantTZWarned.LoadOrStore(schema, struct{}{}); !loaded {
		log.Printf("[ENERGY_V2] schema=%s timezone unset (no settings.timezone, no REPORT_TZ env) — falling back to UTC", schema)
	}
	return "UTC"
}

// dispatchIngestRefresh schedules recovery even when the inline cache failed.
// Only a successful inline refresh may opportunistically trigger a report.
func dispatchIngestRefresh(dates []string, cacheReady bool, refresh func([]string, bool), report func()) {
	if refresh != nil {
		refresh(dates, cacheReady)
	}
	if cacheReady && report != nil {
		go report()
	}
}

// makeTodayDerivedStateRefresh retains the complete mutation path for dirty
// dates, while successful ingestion skips only the aggregate cache stage.
func makeTodayDerivedStateRefresh(ctx context.Context, db *storage.DB, schema string, defaults storage.NotifyConfig, coordinator *storage.TodayDerivedStateCoordinator, aiConfig func() storage.AIConfig) func([]string, bool) {
	return func(dates []string, cacheReady bool) {
		coordinator.TriggerRefresh(ctx, db, schema, storage.TodayDerivedRefresh{Dates: dates, CacheReady: cacheReady}, func(affected []string) error {
			if len(affected) == 0 {
				return nil
			}
			log.Printf("[%s] today derived state: rebuilding %d date(s)", schema, len(affected))
			return db.RefreshChangedCache(ctx, affected)
		}, func(affected []string) error {
			// A failed timezone read returns an error: the coordinator retries
			// the stage instead of repairing a window on the wrong zone.
			tz, now, err := tenantRepairWindow(db, defaults, schema)
			if err != nil {
				return err
			}
			return db.RepairHistoricalDependencies(ctx, affected, tz, now)
		}, func() string {
			return tenantTZOrUTC(db, defaults, schema)
		}, func() error {
			lang := db.GetNotifyConfig(defaults).Lang
			if lang == "" {
				lang = "en"
			}
			cfg := aiConfig()
			if !storage.TodayInsightsB1PreviewEnabled(db) {
				// Approval for the retired narrative is not approval for the new
				// independent AI Insight. Match the request path's preview gate.
				cfg = storage.AIConfig{}
			}
			snapshot, err := db.RefreshTodayInsightSnapshotWithFingerprint(ctx, lang, storage.AIInsightGenerationFingerprint(cfg, lang))
			if err != nil {
				log.Printf("[%s] today insight snapshot: %v", schema, err)
				return err
			}
			if err := db.RefreshLegacyEnergyBankSnapshot(lang); err != nil {
				return fmt.Errorf("refresh legacy energy bank snapshot: %w", err)
			}
			// Facts are ready before provider work is queued. Use the independent
			// slot writer, never the retired overall-only narrative writer.
			return db.ScheduleSnapshotAIInsights(ctx, snapshot, cfg, lang, "derived_refresh")
		})
	}
}

func tenantLocalNow(db *storage.DB, defaults storage.NotifyConfig) time.Time {
	cfg := db.GetNotifyConfig(defaults)
	loc := time.Local
	if tz := cfg.Timezone; tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	return time.Now().In(loc)
}

// buildNotifyCfg copies storage NotifyConfig (DB-backed) into notify.Config
// (consumed by the bot). Centralised so adding a new field doesn't require
// finding all three call sites.
func buildNotifyCfg(db *storage.DB, c storage.NotifyConfig) notify.Config {
	cfg := notify.Config{
		Token:                c.Token,
		ChatID:               c.ChatID,
		Lang:                 c.Lang,
		Timezone:             c.Timezone,
		MorningWeekdayHour:   c.MorningWeekdayHour,
		MorningWeekendHour:   c.MorningWeekendHour,
		EveningWeekdayHour:   c.EveningWeekdayHour,
		EveningWeekendHour:   c.EveningWeekendHour,
		TelegramRichMessages: c.TelegramRichMessages,
		TelegramDisabled:     c.TelegramDisabled,
		DaytimeEnabled:       c.DaytimeEnabled,
		DaytimeStartHour:     c.DaytimeStartHour,
		DaytimeEndHour:       c.DaytimeEndHour,
		MorningCapHour:       c.MorningCapHour,
	}
	loc := time.Local
	if c.Timezone != "" {
		if configured, err := time.LoadLocation(c.Timezone); err == nil {
			loc = configured
		}
	}
	if h, m, ok := db.GetTypicalWakeTime(14, loc); ok {
		cfg.TypicalWakeHour = h
		cfg.TypicalWakeMinute = m
		cfg.TypicalWakeOK = true
	}
	return cfg
}

func makeTestNotifyFn(db *storage.DB, mgr *tenants.Manager, schema string, notifyDefaults storage.NotifyConfig) func(string) error {
	return func(kind string) error {
		scfg := db.GetNotifyConfig(notifyDefaults)
		if !scfg.HasTelegramCredentials() {
			return fmt.Errorf("Telegram not configured: set TELEGRAM_TOKEN and TELEGRAM_CHAT_ID")
		}
		if kind == "connection" {
			// Explicit "Test Telegram connection" exception: allowed even when
			// telegram_notifications_enabled=false so operators can verify bot
			// credentials before re-enabling Telegram notifications.
			bot := notify.NewBot(scfg.Token, scfg.ChatID)
			return bot.Send("Health Sync: Telegram connection test OK.")
		}
		if !scfg.Enabled() {
			return notify.ErrTelegramNotificationsDisabled
		}
		ncfg := buildNotifyCfg(db, scfg)
		bot := notify.NewBot(ncfg.Token, ncfg.ChatID)
		if kind == "evening" {
			return notify.SendEveningPreview(bot, db, ncfg)
		}
		// Test-notify renders current deterministic data with whatever AI
		// blocks are already cached for today — no provider call. Preview
		// delivery intentionally bypasses the scheduled report's durable
		// daily key, so every explicit admin click sends a message.
		//
		// Before the v2 verdict cutover (PR #47) the recommendation
		// hash was stable (action_verdict was always "rest" in v1's
		// degenerate state), so calling ensureTodayAIInsight here
		// was a near-free no-op. Post-cutover, action_verdict
		// realistically rotates 1-3 times per day as bank crosses
		// personal-band thresholds — and ensureTodayAIInsight then
		// regenerates the recommendation block on every test click.
		// That burned provider quota for what users reasonably expect
		// to be a free "preview the morning report" button.
		//
		// The live morning scheduler still calls EnsureTodayAIInsight
		// on its own tick (runMorningSmartRetry in this file), so the
		// real morning report still gets the freshest AI blocks. The
		// /api/ai-briefing endpoint also still drives async regen
		// when the dashboard polls a cold cache. The "what's my
		// state right now" query path (planned, not yet built) will
		// regenerate intentionally. Only the explicit "test"
		// admin button is now cache-only.
		ncfg.AIConfig = db.GetAIConfig(mgr.AIDefaultsFor(context.Background(), schema))
		return notify.SendMorningPreview(bot, db, ncfg)
	}
}

// registerCheckinWebhook mounts the Telegram callback handler on mux.
// Three-step secret lookup via registry.ResolveOrGenerateWebhookSecrets:
//  1. health_registry.global_settings (persisted from previous boot)
//  2. env (TELEGRAM_WEBHOOK_SECRET / TELEGRAM_WEBHOOK_TOKEN_HEADER)
//  3. generate fresh pair and persist
//
// When reg is nil (legacy bootstrap without registry — e.g. forced
// single-user mode), falls back to env-only: webhook stays disabled
// if env not set, preserving the previous behaviour.
//
// baseURL is the publicly-reachable scheme+host the webhook URL is
// constructed from. If it's not HTTPS we log a startup warning —
// Telegram setWebhook will reject every Register call, and surfacing
// this at boot beats letting the operator discover it on their first
// failed save.
//
// Used from both runSingleTenant (legacy mode) and the multi-tenant
// mux build so neither path falls through silently.
func registerCheckinWebhook(mux *http.ServeMux, mgr *tenants.Manager, reg *registry.Registry, notifyDefaults storage.NotifyConfig, baseURL string, refreshToday func(*storage.DB, string)) {
	envSecret := os.Getenv("TELEGRAM_WEBHOOK_SECRET")
	envToken := os.Getenv("TELEGRAM_WEBHOOK_TOKEN_HEADER")

	var secret, tokenHeader, source string
	if reg != nil {
		secret, tokenHeader, source = reg.ResolveOrGenerateWebhookSecrets(context.Background(), envSecret, envToken)
	} else {
		// Legacy bootstrap path: registry unavailable. Use env only;
		// no auto-generation (we have nowhere to persist generated
		// values). When env not set, webhook stays disabled.
		secret, tokenHeader, source = envSecret, envToken, "env"
		if secret == "" || tokenHeader == "" {
			return
		}
	}
	if secret == "" || tokenHeader == "" {
		log.Printf("registerCheckinWebhook: secrets unavailable (source=%s); webhook disabled", source)
		return
	}

	// Defensive: Telegram setWebhook rejects non-HTTPS URLs. If the
	// operator's BASE_URL isn't https://, the handler still mounts
	// (so cleanup deleteWebhook calls keep working — those don't
	// need a URL), but the registrar will fail every Register call
	// with reason=bad_request. Surface this at startup so the
	// operator sees it without waiting for the first save → failed
	// → log dig.
	if !strings.HasPrefix(baseURL, "https://") {
		log.Printf("WARN registerCheckinWebhook: BASE_URL=%q is not HTTPS — Telegram setWebhook will reject Register calls. Set BASE_URL=https://<your-domain> in env. (Webhook handler still mounted; existing registrations work, but rotation/new-token saves will fail until BASE_URL is fixed.)", baseURL)
	}

	mux.HandleFunc("/api/telegram/webhook/", notify.NewWebhookHandler(notify.WebhookConfig{
		Secret:      secret,
		TokenHeader: tokenHeader,
		TenantFinder: func(chat string) (notify.CheckinTenant, bool) {
			db, schema, ok := mgr.DBForTelegramChatID(context.Background(), notifyDefaults, chat)
			if !ok {
				return notify.CheckinTenant{}, false
			}
			cfg := db.GetNotifyConfig(notifyDefaults)
			todayInTZ := time.Now().In(storage.ResolveReportLocation(cfg.Timezone)).Format("2006-01-02")
			bot := notify.NewBot(cfg.Token, cfg.ChatID)
			var refresh func()
			if refreshToday != nil {
				refresh = func() { refreshToday(db, schema) }
			}
			return notify.CheckinTenant{
				Schema:    schema,
				Lang:      cfg.Lang,
				TodayInTZ: todayInTZ,
				Router:    &liveCheckinRouter{db: db, bot: bot, todayInTZ: todayInTZ, checkinMu: mgr.CheckinSendMuFor(schema), refreshToday: refresh},
			}, true
		},
	}))
	log.Printf("Telegram webhook registered at /api/telegram/webhook/<secret> (source=%s)", source)
}

// liveCheckinRouter is the production notify.CheckinAnswerRouter for
// one tenant. Created per inbound webhook update by the TenantFinder
// closure so each instance binds the right DB, Bot, and check-in lock.
type liveCheckinRouter struct {
	db           *storage.DB
	bot          *notify.Bot
	todayInTZ    string
	checkinMu    *sync.Mutex
	refreshToday func()
}

func (r *liveCheckinRouter) SaveAnswer(date, source, answer string, answeredAt time.Time) (string, error) {
	if r.checkinMu != nil {
		r.checkinMu.Lock()
		defer r.checkinMu.Unlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := r.db.AnswerCheckinByDate(ctx, date, r.todayInTZ, storage.CheckinChannelTelegram, answer, answeredAt)
	if err != nil {
		return "", err
	}
	if res.Status == storage.CheckinAnswerStatusSaved && res.Timing == storage.CheckinTimingOnTime {
		if evidenceErr := r.db.RecordWakeCheckinEvidence(date, answeredAt); evidenceErr != nil {
			log.Printf("checkin: record wake evidence for %s: %v", date, evidenceErr)
		}
		if r.refreshToday != nil {
			r.refreshToday()
		}
	}
	return res.EffectiveStatus, nil
}
func (r *liveCheckinRouter) SaveContextPromptAnswer(promptID, category, source string, answeredAt time.Time) (string, error) {
	return r.db.SaveContextPromptAnswer(promptID, category, source, answeredAt)
}
func (r *liveCheckinRouter) SaveWakeFeedbackAnswer(date, response string, answeredAt time.Time) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := r.db.AnswerWakeFeedbackByDate(ctx, date, r.todayInTZ, storage.CheckinChannelTelegram, response, answeredAt)
	if err != nil {
		return "", err
	}
	return res.Response, nil
}
func (r *liveCheckinRouter) AnswerCallbackQuery(qid, text string) error {
	return r.bot.AnswerCallbackQuery(qid, text)
}

// makeMorningTrigger also serves the scheduled retry path. AI generation is
// asynchronous, but report delivery waits for a matching cache on later ticks.
// Check-ins remain independent from the report AI budget.
func makeMorningTrigger(ctx context.Context, db *storage.DB, sendMu *sync.Mutex, mgr *tenants.Manager, reg *registry.Registry, schema string, defaults storage.NotifyConfig, apnsSender apnspush.TransportSender) func() {
	return func() {
		if ctx.Err() != nil {
			return
		}
		cfg := db.GetNotifyConfig(defaults)
		inboxEnabled := storage.IsInAppInboxEnabled(db)
		telegramEnabled := cfg.Enabled()
		if !inboxEnabled && !telegramEnabled {
			return
		}
		ncfg := buildNotifyCfg(db, cfg)
		loc := reportTimezone(ncfg)
		now := time.Now().In(loc)
		if now.Hour() < 5 {
			return
		}
		today := now.Format("2006-01-02")
		var bot *notify.Bot
		if telegramEnabled {
			bot = notify.NewBot(cfg.Token, cfg.ChatID)
		}
		reportDone := morningReportDoneForLifecycle(db, today, inboxEnabled, telegramEnabled)
		eligible := reportDone
		if !reportDone {
			wake, err := db.ComputeMorningWakeStatus(today, loc, now)
			if err != nil {
				log.Printf("morning report: wake detection: %v", err)
			}
			action := notify.DecideMorningAction(notify.MorningGateInputs{Now: now, Cap: ncfg.MorningCapTime(now), WakeReady: err == nil && wake.Ready})
			eligible = action == notify.MorningActionForce || action == notify.MorningActionSendReport

			ncfg.AIConfig = db.GetAIConfig(mgr.AIDefaultsFor(ctx, schema))
			if morningAIShouldPrewarm(ncfg, now, eligible) {
				db.EnsureTodayAIInsightAsyncContext(ctx, ncfg.AIConfig, cfg.Lang)
			}
			if inboxEnabled {
				published, _, pubErr := db.GetPublishedMorningInboxReport(ctx, today)
				if pubErr != nil {
					log.Printf("morning report: read published inbox report: %v", pubErr)
				}
				if published != nil {
					eligible = true
				} else if eligible {
					deadline := morningAIReportDeadline(db, cfg.Lang, today, now)
					if sendMu != nil {
						sendMu.Lock()
					}
					if existing, _, err := db.GetPublishedMorningInboxReport(ctx, today); err == nil && existing != nil {
						published = existing
					} else {
						ready, failed := false, false
						aiErr := error(nil)
						if ncfg.AIConfig.Enabled() {
							var briefing *health.BriefingResponse
							briefing, aiErr = db.GetHealthBriefing(cfg.Lang)
							if aiErr == nil {
								_, blocks, generationFailed, stateErr := db.MorningReportAIState(ctx, ncfg.AIConfig, cfg.Lang, today, briefing)
								if stateErr != nil {
									log.Printf("morning report: AI cache evidence unavailable: %v", stateErr)
								}
								ready = stateErr == nil && len(blocks) != 0
								failed = stateErr == nil && generationFailed
							}
						}
						gateNow := time.Now().In(loc)
						if ncfg.AIConfig.Enabled() {
							log.Printf("morning report: AI gate ready=%v failed=%v wait_elapsed=%s wait_expired=%v", ready, failed, gateNow.Sub(deadline.Add(-morningAIWaitBudget)).Round(time.Millisecond), !gateNow.Before(deadline))
						}
						if aiErr == nil && morningAIAllowsReport(ncfg.AIConfig.Enabled(), ready, failed, gateNow, deadline) {
							fallbackReason := ""
							if ncfg.AIConfig.Enabled() && !ready {
								log.Printf("morning report: AI fallback failed=%v wait_expired=%v", failed, !time.Now().Before(deadline))
								fallbackReason = "wait_budget_exhausted"
								if failed {
									fallbackReason = "generation_failed"
								}
							}
							var publishErr error
							published, _, _, _, publishErr = notify.PublishMorningSmartOpts(db, ncfg, notify.MorningSendOpts{
								Force:            action == notify.MorningActionForce,
								RequireAI:        ready,
								AIFallbackReason: fallbackReason,
							})
							if publishErr != nil {
								log.Printf("morning report: publish inbox: %v", publishErr)
							}
						}
					}
					if sendMu != nil {
						sendMu.Unlock()
					}
				}
				if published != nil && telegramEnabled && !db.HasSettledMorningReport(today) {
					runMorningReportAttempt(sendMu,
						func() bool { return db.HasSettledMorningReport(today) },
						func() (bool, string, error) {
							attempted, err := notify.DeliverMorningReportToTelegram(bot, db, ncfg, published)
							return attempted, "inbox_published", err
						},
						func() error { return db.MarkMorningReportSent(today) })
				}
			} else if eligible {
				deadline := morningAIReportDeadline(db, cfg.Lang, today, now)
				runMorningReportAttempt(sendMu,
					func() bool { return db.HasSettledMorningReport(today) },
					func() (bool, string, error) {
						ready, failed := false, false
						if ncfg.AIConfig.Enabled() {
							briefing, err := db.GetHealthBriefing(cfg.Lang)
							if err != nil {
								return false, "evidence_error", err
							}
							_, blocks, generationFailed, err := db.MorningReportAIState(ctx, ncfg.AIConfig, cfg.Lang, today, briefing)
							if err != nil {
								log.Printf("morning report: AI cache evidence unavailable: %v", err)
							}
							ready = err == nil && len(blocks) != 0
							failed = err == nil && generationFailed
						}
						gateNow := time.Now().In(loc)
						if ncfg.AIConfig.Enabled() {
							log.Printf("morning report: AI gate ready=%v failed=%v wait_elapsed=%s wait_expired=%v", ready, failed, gateNow.Sub(deadline.Add(-morningAIWaitBudget)).Round(time.Millisecond), !gateNow.Before(deadline))
						}
						if !morningAIAllowsReport(ncfg.AIConfig.Enabled(), ready, failed, gateNow, deadline) {
							return false, "ai_pending", nil
						}
						if ncfg.AIConfig.Enabled() && !ready {
							log.Printf("morning report: AI fallback failed=%v wait_expired=%v", failed, !time.Now().Before(deadline))
						}
						fallbackReason := ""
						if ncfg.AIConfig.Enabled() && !ready {
							fallbackReason = "wait_budget_exhausted"
							if failed {
								fallbackReason = "generation_failed"
							}
						}
						return notify.SendMorningSmartOpts(bot, db, ncfg, notify.MorningSendOpts{Force: action == notify.MorningActionForce, RequireAI: ready, AIFallbackReason: fallbackReason})
					},
					func() error { return db.MarkMorningReportSent(today) })
			}
		}
		// A failed report must not prevent the independent question. Conversely,
		// check-in errors cannot affect a report that has already been attempted.
		runTenantCheckinCycle(db, mgr, reg, schema, bot, ncfg, time.Now().In(loc), eligible)
		if apnsSender != nil {
			if err := apnspush.ProcessTenantDeliveries(ctx, db, apnsSender, defaults, time.Now(), 20); err != nil {
				log.Printf("apns: deliver after morning trigger: %v", err)
			}
		}
	}
}

// morningCheckinEnabled follows the same availability contract as the
// webhook registrar. Source of truth depends on whether the
// registry is initialised: when reg != nil, health_registry.global_settings
// is authoritative (lazy-init at startup writes there); otherwise env
// vars are the only source the webhook registrar could have used.
// Drift between the two callers silently disables check-in, so the
// implementation lives in one place.
func morningCheckinEnabled(reg *registry.Registry) bool {
	if reg != nil {
		return reg.GetGlobalSetting(context.Background(), "webhook_secret") != "" &&
			reg.GetGlobalSetting(context.Background(), "webhook_token_header") != ""
	}
	return os.Getenv("TELEGRAM_WEBHOOK_SECRET") != "" &&
		os.Getenv("TELEGRAM_WEBHOOK_TOKEN_HEADER") != ""
}

func runReportScheduler(ctx context.Context, db *storage.DB, mgr *tenants.Manager, reg *registry.Registry, schema string, defaults storage.NotifyConfig, baseURL string, onDayRollover func(), apnsSender apnspush.TransportSender) {
	lastTenantDay := ""
schedulerLoop:
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		currentTenantDay := db.Today()
		if lastTenantDay != "" && currentTenantDay != lastTenantDay && onDayRollover != nil {
			log.Printf("[%s] report scheduler: tenant day rolled over %s -> %s; refreshing Today derived state", schema, lastTenantDay, currentTenantDay)
			onDayRollover()
		}
		lastTenantDay = currentTenantDay

		cfg := db.GetNotifyConfig(defaults)
		inboxEnabled := storage.IsInAppInboxEnabled(db)
		if !inboxEnabled && !cfg.Enabled() {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Minute):
			}
			continue
		}

		ncfg := buildNotifyCfg(db, cfg)

		now := time.Now()
		nextMorning := ncfg.NextMorning(now)
		nextEvening := ncfg.NextEvening(now)

		isMorning := nextMorning.Before(nextEvening)
		next := nextEvening
		if isMorning {
			next = nextMorning
		}

		log.Printf("report scheduler: next %s report at %s",
			map[bool]string{true: "morning", false: "evening"}[isMorning],
			next.Format("2006-01-02 15:04"))

		for time.Until(next) > 0 {
			wait := time.Until(next)
			if wait > time.Minute {
				wait = time.Minute
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			now = time.Now()
			currentTenantDay = db.Today()
			if currentTenantDay != lastTenantDay && onDayRollover != nil {
				log.Printf("[%s] report scheduler: tenant day rolled over %s -> %s; refreshing Today derived state", schema, lastTenantDay, currentTenantDay)
				onDayRollover()
			}
			lastTenantDay = currentTenantDay
			refreshed := buildNotifyCfg(db, db.GetNotifyConfig(defaults))
			if reportScheduleChanged(now, next, isMorning, ncfg, refreshed) {
				continue schedulerLoop
			}
			if !now.Before(next) {
				break
			}
		}

		cfg = db.GetNotifyConfig(defaults)
		inboxEnabled = storage.IsInAppInboxEnabled(db)
		if !inboxEnabled && !cfg.Enabled() {
			continue
		}
		ncfg = buildNotifyCfg(db, cfg)
		var bot *notify.Bot
		if cfg.Enabled() {
			bot = notify.NewBot(cfg.Token, cfg.ChatID)
		}
		if isMorning {
			runMorningSmartRetry(ctx, bot, db, mgr, reg, schema, ncfg, baseURL, apnsSender)
		} else if inboxEnabled || cfg.Enabled() {
			log.Println("report scheduler: sending evening report…")
			if err := retryEveningSnapshotUnavailable(ctx, next, reportTimezone(ncfg), time.Now, waitForContext, func() error {
				if inboxEnabled {
					return notify.PublishEveningToInboxAndTelegram(ctx, bot, db, ncfg)
				}
				return notify.SendEvening(bot, db, ncfg)
			}); err != nil {
				log.Printf("report scheduler: evening send error: %v", err)
			}
		}
	}
}

const eveningSnapshotRetryInterval = time.Minute

func reportTimezone(cfg notify.Config) *time.Location {
	return storage.ResolveReportLocation(cfg.Timezone)
}

// retryEveningSnapshotUnavailable retries only while a first-start snapshot
// is unavailable. SendEvening returns before reserving the durable delivery,
// so each retry remains safe; retries stop at the tenant-local day boundary.
func retryEveningSnapshotUnavailable(ctx context.Context, scheduledAt time.Time, loc *time.Location, now func() time.Time, pause func(context.Context, time.Duration) error, send func() error) error {
	scheduledDate := scheduledAt.In(loc).Format("2006-01-02")
	for {
		if now().In(loc).Format("2006-01-02") != scheduledDate {
			return notify.ErrDashboardSnapshotUnavailable
		}
		err := send()
		if !errors.Is(err, notify.ErrDashboardSnapshotUnavailable) {
			return err
		}
		log.Printf("report scheduler: dashboard snapshot unavailable; retrying in %s", eveningSnapshotRetryInterval)
		if err := pause(ctx, eveningSnapshotRetryInterval); err != nil {
			return err
		}
	}
}

func waitForContext(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func reportScheduleChanged(now, expected time.Time, expectedMorning bool, original, refreshed notify.Config) bool {
	if reportScheduleSignature(original) != reportScheduleSignature(refreshed) {
		return true
	}
	if !now.Before(expected) {
		return false
	}
	morning, evening := refreshed.NextMorning(now), refreshed.NextEvening(now)
	isMorning := morning.Before(evening)
	next := evening
	if isMorning {
		next = morning
	}
	return isMorning != expectedMorning || !next.Equal(expected)
}

type reportSchedule struct {
	timezone                       string
	morningWeekday, morningWeekend int
	eveningWeekday, eveningWeekend int
}

func reportScheduleSignature(cfg notify.Config) reportSchedule {
	return reportSchedule{
		timezone:       cfg.Timezone,
		morningWeekday: cfg.MorningWeekdayHour, morningWeekend: cfg.MorningWeekendHour,
		eveningWeekday: cfg.EveningWeekdayHour, eveningWeekend: cfg.EveningWeekendHour,
	}
}

// runMorningSmartRetry attempts the scheduled factual report once. The minute
// lifecycle owns subsequent retries without holding up evening scheduling.
func runMorningSmartRetry(ctx context.Context, bot *notify.Bot, db *storage.DB, mgr *tenants.Manager, reg *registry.Registry, schema string, ncfg notify.Config, baseURL string, apnsSender apnspush.TransportSender) {
	// The independent minute loop owns retries and reminders even after this
	// scheduled invocation returns or the daily report has already been sent.
	makeMorningTrigger(ctx, db, mgr.MorningSendMuFor(schema), mgr, reg, schema, mgr.NotifyDefaultsFor(schema), apnsSender)()
	if storage.IsInAppInboxEnabled(db) || (bot != nil && ncfg.Enabled()) {
		notify.MaybeFireAll(bot, db, ncfg, baseURL)
	}
}

func trySendWakeFeedbackAfterMorning(bot *notify.Bot, db *storage.DB, cfg notify.Config, date string, now time.Time, inboxEnabled, telegramAvailable bool) bool {
	if db == nil {
		return false
	}
	if inboxEnabled {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		fb, exists, err := db.GetCanonicalWakeFeedback(ctx, date)
		if err != nil {
			log.Printf("wake feedback: load existing prompt for %s: %v", date, err)
			return false
		}
		if !storage.IsWakeFeedbackEnabled(db) {
			return exists
		}
		proposed := fb.ProposedValue
		confidence := ""
		if !exists {
			metric, err := db.GetDerivedMetric(storage.DerivedMetricWakeTime, date)
			if err != nil || metric == nil || metric.ValueTimestamp == nil {
				return false
			}
			var meta struct {
				Confidence string `json:"confidence"`
			}
			_ = json.Unmarshal(metric.Metadata, &meta)
			confidence = meta.Confidence
			if confidence == storage.WakeConfidenceHigh {
				recent, err := db.HasRecentDerivedMetricFeedback(storage.DerivedMetricWakeTime, "", date, 7)
				if err != nil || recent {
					return false
				}
			}
			proposed, err = json.Marshal(metric.ValueTimestamp)
			if err != nil {
				return false
			}
		}
		_, fb, created, err := db.EnsureCanonicalWakeFeedbackPrompt(ctx, date, proposed, confidence, now)
		if err != nil {
			log.Printf("wake feedback: ensure inbox prompt for %s: %v", date, err)
			return exists
		}
		if created {
			log.Printf("wake feedback: published inbox prompt for %s", date)
		}
		if telegramAvailable && bot != nil {
			if err := notify.DeliverWakeFeedbackToTelegram(bot, db, cfg.Lang, fb, now.Location()); err != nil {
				log.Printf("wake feedback: telegram delivery for %s: %v", date, err)
			}
		}
		return true
	}
	if !telegramAvailable || bot == nil || !storage.IsWakeFeedbackEnabled(db) {
		return false
	}
	sent, err := notify.SendWakeFeedbackPrompt(bot, db, cfg.Lang, date, now)
	if err != nil {
		log.Printf("wake feedback: send for %s: %v", date, err)
		return sent
	}
	if sent {
		log.Printf("wake feedback: prompt sent for %s", date)
	}
	return sent
}

func trySendContextPromptAfterMorning(bot *notify.Bot, db *storage.DB, cfg notify.Config, signalDate string, now time.Time, inboxEnabled, telegramAvailable bool) {
	if !storage.IsContextPromptsEnabled(db) {
		return
	}
	promptDate := now.Format("2006-01-02")
	if inboxEnabled {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, prompt, created, err := db.PublishLowSleepContextPromptToInbox(ctx, signalDate, promptDate, now, now.Add(36*time.Hour))
		cancel()
		if err != nil {
			log.Printf("context prompt: publish inbox low_sleep date=%s: %v", signalDate, err)
			return
		}
		if !created || prompt == nil {
			return
		}
		log.Printf("context prompt: published inbox low_sleep prompt=%s date=%s", prompt.PromptID, signalDate)
		if telegramAvailable && bot != nil {
			if err := notify.DeliverContextPromptToTelegram(bot, db, cfg.Lang, prompt); err != nil {
				log.Printf("context prompt: telegram delivery prompt=%s date=%s: %v", prompt.PromptID, signalDate, err)
			}
		}
		return
	}
	if !telegramAvailable || bot == nil {
		return
	}
	prompt, reserved, err := db.ReserveLowSleepContextPrompt(signalDate, promptDate, now, now.Add(36*time.Hour))
	if err != nil {
		log.Printf("context prompt: reserve low_sleep date=%s: %v", signalDate, err)
		return
	}
	if !reserved || prompt == nil {
		return
	}
	if err := notify.SendContextPrompt(bot, db, cfg.Lang, prompt, now); err != nil {
		log.Printf("context prompt: send low_sleep prompt=%s date=%s: %v", prompt.PromptID, signalDate, err)
		return
	}
	log.Printf("context prompt: sent low_sleep prompt=%s date=%s", prompt.PromptID, signalDate)
}

// runCompletedNightSleepCoordinator runs a bounded historical reconciliation
// once at startup. Thereafter ingestion reconciles the one changed commitment
// inline and this timer only advances provisional rows at finalization time.
// It is deliberately independent from requests and AI generation so the
// factual fallback is always available during failures.
func runCompletedNightSleepCoordinator(ctx context.Context, db *storage.DB, schema string) {
	const interval = time.Minute
	if err := db.ReconcileRecentCompletedNightSleep(ctx, time.Now()); err != nil {
		log.Printf("[%s] completed-night startup reconciliation: %v", schema, err)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := db.FinalizeCompletedNightSleep(ctx, time.Now()); err != nil {
				log.Printf("[%s] completed-night finalization: %v", schema, err)
			}
		}
	}
}

// runDailyQualityScan ticks once per day at 03:00 (REPORT_TZ or system local)
// and calls MarkSuspectPoints to flag z-score outliers in the last 7 days of
// autonomic metrics. Cheap (~one query per metric) and idempotent — re-running
// only flips quality='ok' rows whose deviation exceeds 3σ.
func runDailyQualityScan(db *storage.DB, schema string, defaults storage.NotifyConfig, refreshToday func([]string)) {
	for {
		// Resolve tz per iteration so per-tenant settings.timezone overrides
		// the env default — same pattern as runReportScheduler.
		cfg := db.GetNotifyConfig(defaults)
		loc := time.Local
		if tz := cfg.Timezone; tz != "" {
			if l, err := time.LoadLocation(tz); err == nil {
				loc = l
			}
		}
		now := time.Now().In(loc)
		next := time.Date(now.Year(), now.Month(), now.Day(), 3, 0, 0, 0, loc)
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		log.Printf("[%s] daily quality scan: next run at %s", schema, next.Format("2006-01-02 15:04 MST"))
		time.Sleep(time.Until(next))

		flagged, err := db.MarkSuspectPoints(7, 3)
		if err != nil {
			log.Printf("[%s] daily quality scan: %v", schema, err)
		} else {
			total := 0
			for _, n := range flagged {
				total += n
			}
			if total == 0 {
				log.Printf("[%s] daily quality scan: no suspect points", schema)
			} else {
				log.Printf("[%s] daily quality scan: flagged %d points across %d metrics: %v", schema, total, len(flagged), flagged)
			}
		}

		now = time.Now().In(loc)
		today := now.Format("2006-01-02")
		if refreshToday != nil {
			refreshToday([]string{today})
		}
		if deleted, err := db.PruneContextPromptInteractions(now); err != nil {
			log.Printf("[%s] context prompt retention: %v", schema, err)
		} else if deleted > 0 {
			log.Printf("[%s] context prompt retention: pruned %d rows", schema, deleted)
		}
	}
}

// migrateGlobalAIIfNeeded copies an admin tenant's per-tenant Gemini
// settings into installation-wide global_settings on first startup after
// the global-config switchover (PR #16). No-op when global already has
// a key (idempotent), when there's no admin user, or when the admin's
// own tenant has no gemini_api_key. Picks the first admin in
// creation order so the choice is deterministic.
func migrateGlobalAIIfNeeded(
	ctx context.Context, reg *registry.Registry, mgr *tenants.Manager, users []registry.User,
) error {
	if reg == nil {
		return nil
	}
	g := reg.GetAllGlobalSettings(ctx)
	if g["gemini_api_key"] != "" {
		return nil // already migrated or set explicitly
	}
	var admin *registry.User
	for i, u := range users {
		if u.IsAdmin {
			admin = &users[i]
			break
		}
	}
	if admin == nil {
		return nil
	}
	db, err := mgr.GetOrCreate(ctx, admin.SchemaName)
	if err != nil {
		return fmt.Errorf("open admin pool: %w", err)
	}
	apiKey := db.GetSetting("gemini_api_key", "")
	if apiKey == "" {
		return nil
	}
	out := map[string]string{"gemini_api_key": apiKey}
	if v := db.GetSetting("gemini_model", ""); v != "" {
		out["gemini_model"] = v
	}
	if v := db.GetSetting("gemini_max_tokens", ""); v != "" {
		out["gemini_max_tokens"] = v
	}
	if err := reg.SaveGlobalSettings(ctx, out); err != nil {
		return fmt.Errorf("save global: %w", err)
	}
	log.Printf("global AI migration: copied %d gemini_* keys from %s tenant",
		len(out), admin.SchemaName)
	return nil
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func mustParseForwardAuthConfig(enabled bool) []*net.IPNet {
	raw := strings.TrimSpace(os.Getenv("TRUSTED_FORWARD_AUTH_NETWORK"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("TRUSTED_FORWARD_AUTH_NETWORKS"))
	}
	if raw == "" {
		if enabled {
			log.Fatal("TRUST_FORWARD_AUTH requires explicit TRUSTED_FORWARD_AUTH_NETWORK CIDR configuration")
		}
		return nil
	}
	nets, err := ui.ValidateForwardAuthConfig(enabled, raw)
	if err != nil {
		log.Fatalf("invalid TRUSTED_FORWARD_AUTH_NETWORK: %v", err)
	}
	return nets
}

func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	if v := os.Getenv(key); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return fallback
}
