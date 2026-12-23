package tenants

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/ai"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
)

// TenantCallbacks holds per-tenant lifecycle functions registered by main.
type TenantCallbacks struct {
	Backfill      func(force bool)
	BackfillDates func(dates []string)
	// IngestRefresh distinguishes already refreshed caches from failed inline work.
	IngestRefresh func(dates []string, cacheReady bool)
	// MorningTrigger is the opportunistic ingest-driven morning-report
	// trigger for this tenant. Called by the shared mux's onNewData hook
	// when fresh health data lands so the report can fire earlier than
	// the scheduled morning hour once the canonical wake detector is ready. nil means the tenant
	// does not participate in ingest-driven sends (e.g. legacy single-
	// user mode wires the call directly without going through callbacks).
	MorningTrigger func()
	// MorningSendMu serialises the "check HasSentMorningReport → send →
	// MarkMorningReportSent" critical section across the scheduler loop
	// and the ingest-driven trigger. Without it the two paths can each
	// observe HasSent=false within the same narrow window and produce
	// duplicate reports (TOCTOU). nil means single-user legacy
	// mode where only one sender path exists.
	MorningSendMu *sync.Mutex
	// CheckinSendMu serializes prompt/reminder sends with answers, independently of reports.
	CheckinSendMu  *sync.Mutex
	NotifyDefaults storage.NotifyConfig
	AIDefaults     storage.AIConfig
}

type entry struct {
	db                *storage.DB
	callbacks         *TenantCallbacks
	tenantID          uuid.UUID
	dbRole            string
	credentialVersion int
	schemaName        string
	contractVersion   int
	contractChecksum  string
}

// Manager holds one DB pool per tenant schema and routes requests by API key
// or username. Tenant pools are created lazily on first access.
type Manager struct {
	reg                managerRegistry
	connStr            string
	metadata           tenantMetadataLoader
	isolationEnabled   bool
	deriver            CredentialDeriver
	openRestricted     restrictedPoolOpener
	assertIdentity     func(context.Context, *storage.DB, string, string) error
	readTenantIdentity func(context.Context, *storage.DB) (storage.TenantIdentity, error)
	closeDB            func(*storage.DB)
	mu                 sync.RWMutex
	tenants            map[string]*entry // schema_name → entry
	operations         map[string]*poolOperation
	closed             bool

	// legacyMode is set when health_registry could not be created.
	// In this mode a single fallback DB is used for all requests.
	legacyMode            bool
	legacyDB              *storage.DB
	legacyKey             string // API_KEY env value
	legacyHash            string // sha256(UI_PASSWORD) env value
	legacyCallbacks       *TenantCallbacks
	legacyCallbacksSchema string
}

// poolOperation coalesces both cached-pool validation and pool creation for one
// schema. This prevents one concurrent validator returning a pool while another
// closes it, and makes initial-open waiters share the leader's result.
type poolOperation struct {
	done    chan struct{}
	db      *storage.DB
	err     error
	waiters int
	cancel  context.CancelFunc
}

const tenantPoolOperationTimeout = 30 * time.Second

var (
	ErrIsolationMode         = errors.New("tenant manager isolation mode cannot be downgraded to legacy shared mode")
	ErrTenantMetadataChanged = errors.New("tenant registry metadata changed while opening pool; retry")
	ErrManagerClosed         = errors.New("tenant manager is closed")
)

type restrictedPoolOpener func(context.Context, string, string, string, string) (*storage.DB, error)

type tenantMetadataLoader interface {
	GetBySchema(context.Context, string) (*registry.User, error)
}

type managerRegistry interface {
	tenantMetadataLoader
	GetDeviceKey(context.Context, string) (registry.DeviceAccess, error)
	GetByAPIKey(context.Context, string) (*registry.User, error)
	GetByUsername(context.Context, string) (*registry.User, error)
	GetByEmail(context.Context, string) (*registry.User, error)
	GetAllGlobalSettings(context.Context) map[string]string
}

// New creates a Manager backed by the given Registry.
func New(reg *registry.Registry, connStr string) *Manager {
	return &Manager{
		reg:        reg,
		connStr:    connStr,
		metadata:   reg,
		tenants:    make(map[string]*entry),
		operations: make(map[string]*poolOperation),
		closeDB:    func(db *storage.DB) { db.Close() },
	}
}

// NewIsolated creates a Manager that can open only active, metadata-backed
// tenant pools from a credential-free DSN base.
func NewIsolated(metadata managerRegistry, tenantDSNBase string, deriver CredentialDeriver) (*Manager, error) {
	if metadata == nil {
		return nil, fmt.Errorf("tenant metadata loader is required")
	}
	if err := validateTenantDSNBase(tenantDSNBase); err != nil {
		return nil, fmt.Errorf("tenant DSN base: %w", err)
	}
	if err := deriver.validate(); err != nil {
		return nil, err
	}
	m := &Manager{
		reg: metadata, metadata: metadata, connStr: tenantDSNBase,
		isolationEnabled: true, deriver: deriver,
		openRestricted: storage.NewRestrictedTenant,
		assertIdentity: func(ctx context.Context, db *storage.DB, role, schema string) error {
			return db.AssertIdentity(ctx, role, schema)
		},
		readTenantIdentity: func(ctx context.Context, db *storage.DB) (storage.TenantIdentity, error) {
			return db.ReadTenantIdentity(ctx)
		},
		closeDB:    func(db *storage.DB) { db.Close() },
		tenants:    make(map[string]*entry),
		operations: make(map[string]*poolOperation),
	}
	return m, nil
}

// SetLegacyMode configures single-user fallback using env-var credentials.
func (m *Manager) SetLegacyMode(db *storage.DB, apiKey, passwordHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.isolationEnabled {
		return ErrIsolationMode
	}
	m.legacyMode = true
	m.legacyDB = db
	m.legacyKey = apiKey
	m.legacyHash = passwordHash
	return nil
}

// LegacyMode reports whether the server is running in single-user fallback mode.
func (m *Manager) LegacyMode() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.legacyMode
}

// LegacyDB returns the fallback DB (only valid in legacy mode).
func (m *Manager) LegacyDB() *storage.DB {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.legacyDB
}

// LegacyAPIKey returns the fallback API key (only valid in legacy mode).
func (m *Manager) LegacyAPIKey() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.legacyKey
}

// LegacyPasswordHash returns the fallback password hash (only valid in legacy mode).
func (m *Manager) LegacyPasswordHash() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.legacyHash
}

// RegisterCallbacks attaches per-tenant operational callbacks after the tenant
// DB and schedulers have been set up in main.
func (m *Manager) RegisterCallbacks(schema string, cb TenantCallbacks) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.legacyMode {
		m.legacyCallbacksSchema = schema
		m.legacyCallbacks = &cb
		return
	}
	if e, ok := m.tenants[schema]; ok {
		e.callbacks = &cb
	}
}

// callbacksForLocked reads callbacks while the caller holds m.mu.
func (m *Manager) callbacksForLocked(schema string) *TenantCallbacks {
	if m.legacyMode && schema == m.legacyCallbacksSchema {
		return m.legacyCallbacks
	}
	if e, ok := m.tenants[schema]; ok {
		return e.callbacks
	}
	return nil
}

// GetOrCreate returns the DB for schema, creating the pool on first call.
func (m *Manager) GetOrCreate(ctx context.Context, schema string) (*storage.DB, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrManagerClosed
	}
	if pending := m.operations[schema]; pending != nil {
		pending.waiters++
		m.mu.Unlock()
		return waitForPoolOperation(ctx, pending)
	}
	opCtx, cancel := context.WithTimeout(context.Background(), tenantPoolOperationTimeout)
	pending := &poolOperation{done: make(chan struct{}), cancel: cancel}
	m.operations[schema] = pending
	cached := m.tenants[schema]
	m.mu.Unlock()
	go m.runPoolOperation(opCtx, schema, cached, pending)
	return waitForPoolOperation(ctx, pending)
}

func waitForPoolOperation(ctx context.Context, pending *poolOperation) (*storage.DB, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-pending.done:
		return pending.db, pending.err
	}
}

func (m *Manager) runPoolOperation(ctx context.Context, schema string, cached *entry, pending *poolOperation) {
	defer pending.cancel()
	db, cacheEntry, err := m.resolveTenantPool(ctx, schema, cached)
	m.mu.Lock()
	if err == nil && cacheEntry != nil && !m.closed {
		m.tenants[schema] = cacheEntry
	}
	closed := m.closed
	if closed {
		err = ErrManagerClosed
		db = nil
	}
	if closed && cacheEntry != nil {
		m.mu.Unlock()
		m.closeDB(cacheEntry.db)
		m.mu.Lock()
	}
	delete(m.operations, schema)
	pending.db, pending.err = db, err
	close(pending.done)
	m.mu.Unlock()
}

func (m *Manager) resolveTenantPool(ctx context.Context, schema string, cached *entry) (*storage.DB, *entry, error) {
	if cached == nil {
		return m.openTenantPool(ctx, schema)
	}
	if !m.isolationEnabled {
		return cached.db, nil, nil
	}
	current, err := m.loadTenantIdentity(ctx, schema)
	if err != nil {
		return nil, nil, err
	}
	if current.matchesEntry(cached) {
		return cached.db, nil, nil
	}
	// Runtime credential/identity cutover is intentionally unsupported. Tenant
	// workers and callbacks may hold this pool, so retain the complete entry and
	// fail closed until the documented service restart performs a clean cutover.
	return nil, nil, ErrTenantMetadataChanged
}

func (m *Manager) openTenantPool(ctx context.Context, schema string) (*storage.DB, *entry, error) {
	var db *storage.DB
	var err error
	if m.isolationEnabled {
		original, lookupErr := m.loadTenantIdentity(ctx, schema)
		if lookupErr != nil {
			return nil, nil, lookupErr
		}
		password, deriveErr := m.deriver.Derive(original.tenantID, original.dbRole, original.credentialVersion)
		if deriveErr != nil {
			return nil, nil, fmt.Errorf("derive tenant credential for schema %s: %w", schema, deriveErr)
		}
		db, err = m.openRestricted(ctx, m.connStr, original.dbRole, password, original.schemaName)
		if err == nil {
			err = m.assertIdentity(ctx, db, original.dbRole, original.schemaName)
		}
		if err != nil && db != nil {
			m.closeDB(db)
		}
		if err == nil {
			current, refreshErr := m.loadTenantIdentity(ctx, schema)
			if refreshErr != nil || current != original {
				m.closeDB(db)
				if refreshErr != nil {
					return nil, nil, fmt.Errorf("%w: %v", ErrTenantMetadataChanged, refreshErr)
				}
				return nil, nil, ErrTenantMetadataChanged
			}
			return db, original.entry(db), nil
		}
	} else {
		db, err = storage.NewWithSchema(ctx, m.connStr, schema)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("open pool for schema %s: %w", schema, err)
	}
	return db, &entry{db: db}, nil
}

type tenantIdentity struct {
	schemaName        string
	tenantID          uuid.UUID
	dbRole            string
	credentialVersion int
	contractVersion   int
	contractChecksum  string
}

func (m *Manager) loadTenantIdentity(ctx context.Context, schema string) (tenantIdentity, error) {
	user, err := m.metadata.GetBySchema(ctx, schema)
	if err != nil {
		return tenantIdentity{}, fmt.Errorf("load active tenant metadata for schema %s: %w", schema, err)
	}
	if user.ProvisioningState != registry.ProvisioningStateActive || !user.DBIsolationReady || user.TenantID == uuid.Nil || user.SchemaName != schema || user.DBRole != TenantRoleName(user.TenantID) || user.DBCredentialVersion <= 0 || user.SchemaContractVersion != storage.SchemaContractVersion || user.SchemaContractChecksum != storage.SchemaContractChecksum() {
		return tenantIdentity{}, fmt.Errorf("active tenant metadata for schema %s is incomplete or inconsistent", schema)
	}
	return tenantIdentity{schemaName: user.SchemaName, tenantID: user.TenantID, dbRole: user.DBRole, credentialVersion: user.DBCredentialVersion, contractVersion: user.SchemaContractVersion, contractChecksum: user.SchemaContractChecksum}, nil
}

func (i tenantIdentity) entry(db *storage.DB) *entry {
	return &entry{db: db, schemaName: i.schemaName, tenantID: i.tenantID, dbRole: i.dbRole, credentialVersion: i.credentialVersion, contractVersion: i.contractVersion, contractChecksum: i.contractChecksum}
}

func (i tenantIdentity) matchesEntry(e *entry) bool {
	return e != nil && i.schemaName == e.schemaName && i.tenantID == e.tenantID && i.dbRole == e.dbRole && i.credentialVersion == e.credentialVersion && i.contractVersion == e.contractVersion && i.contractChecksum == e.contractChecksum
}

// VerifyTenantContract gates isolated worker startup on matching registry and
// permanent marker metadata. Legacy shared-login mode remains compatible.
func (m *Manager) VerifyTenantContract(ctx context.Context, schema string, db *storage.DB) error {
	if !m.isolationEnabled {
		return nil
	}
	identity, err := m.loadTenantIdentity(ctx, schema)
	if err != nil {
		return err
	}
	marker, err := m.readTenantIdentity(ctx, db)
	if err != nil {
		return err
	}
	if marker.TenantID != identity.tenantID || marker.SchemaContractVersion != identity.contractVersion || marker.SchemaContractChecksum != identity.contractChecksum {
		return errors.New("tenant permanent marker does not match active registry contract")
	}
	return nil
}

// UsesIsolatedPools reports whether runtime pools are bound to verified tenant roles.
func (m *Manager) UsesIsolatedPools() bool { return m.isolationEnabled }

// DBForAPIKey is shared-key only. Device credentials require an HTTP operation.
func (m *Manager) DBForAPIKey(ctx context.Context, key string) (*storage.DB, string, bool, bool) {
	if registry.IsDeviceKey(key) {
		return nil, "", false, false
	}
	if m.LegacyMode() {
		if key == m.LegacyAPIKey() {
			return m.LegacyDB(), "health", true, true
		}
		return nil, "", false, false
	}
	user, err := m.reg.GetByAPIKey(ctx, key)
	if err != nil {
		return nil, "", false, false
	}
	db, err := m.GetOrCreate(ctx, user.SchemaName)
	if err != nil {
		return nil, "", false, false
	}
	return db, user.SchemaName, user.IsAdmin, true
}

// DBForUsername looks up a tenant by username and returns their DB.
func (m *Manager) DBForUsername(ctx context.Context, username string) (*storage.DB, string, bool, bool) {
	if m.LegacyMode() {
		if username == "admin" {
			return m.LegacyDB(), "health", true, true
		}
		return nil, "", false, false
	}
	user, err := m.reg.GetByUsername(ctx, username)
	if err != nil {
		return nil, "", false, false
	}
	db, err := m.GetOrCreate(ctx, user.SchemaName)
	if err != nil {
		return nil, "", false, false
	}
	return db, user.SchemaName, user.IsAdmin, true
}

// DBForEmail looks up a tenant by email address and returns their DB.
func (m *Manager) DBForEmail(ctx context.Context, email string) (*storage.DB, string, bool, bool) {
	if m.LegacyMode() {
		return nil, "", false, false
	}
	user, err := m.reg.GetByEmail(ctx, email)
	if err != nil {
		return nil, "", false, false
	}
	db, err := m.GetOrCreate(ctx, user.SchemaName)
	if err != nil {
		return nil, "", false, false
	}
	return db, user.SchemaName, user.IsAdmin, true
}

// BackfillFor returns the backfill trigger for a schema, or nil.
func (m *Manager) BackfillFor(schema string) func(bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.Backfill
	}
	return nil
}

// BackfillDatesFor returns the date-aware backfill trigger for a schema, or nil.
// Caller passes the explicit set of YYYY-MM-DD dates that need to be rebuilt;
// the implementation typically debounces and runs UpsertRecentCache over the
// union after a short window.
func (m *Manager) BackfillDatesFor(schema string) func([]string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.BackfillDates
	}
	return nil
}

// IngestRefreshFor returns the post-ingest derived-state trigger, or nil.
func (m *Manager) IngestRefreshFor(schema string) func([]string, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.IngestRefresh
	}
	return nil
}

// MorningTriggerFor returns the ingest-driven morning report trigger
// for a schema, or nil when the tenant did not register one (legacy
// single-user mode wires the call directly in its own onNewData).
// Callers should goroutine-dispatch the result so a slow
// publish never blocks the ingest 200-response path.
func (m *Manager) MorningTriggerFor(schema string) func() {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.MorningTrigger
	}
	return nil
}

// MorningSendMuFor returns the per-tenant send-dedup mutex registered
// at startup. Both the scheduler loop and the ingest trigger must lock
// it around their "HasSentMorningReport → send → Mark" sequence so the
// two callers never race and produce a duplicate report.
// Returns nil for tenants without a registered mutex; callers must
// avoid overlapping send paths until startup registers the shared lock.
func (m *Manager) MorningSendMuFor(schema string) *sync.Mutex {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.MorningSendMu
	}
	return nil
}

// CheckinSendMuFor returns the tenant's independent check-in lifecycle lock.
func (m *Manager) CheckinSendMuFor(schema string) *sync.Mutex {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.CheckinSendMu
	}
	return nil
}

// NotifyDefaultsFor returns the notify config defaults for a schema.
func (m *Manager) NotifyDefaultsFor(schema string) storage.NotifyConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cb := m.callbacksForLocked(schema); cb != nil {
		return cb.NotifyDefaults
	}
	return storage.NotifyConfig{}
}

// AIDefaultsFor returns the AI config defaults for a schema, layering
// installation-wide global_settings on top of env-derived defaults so a
// single admin-managed key reaches every tenant whose own settings are
// blank. Per-tenant overrides (in each schema's `settings` table) still
// win — global is a fallback, not a force.
//
// `ctx` is propagated into the registry lookup so request-scoped cancel
// / deadline shut down the DB query along with the HTTP request.
func (m *Manager) AIDefaultsFor(ctx context.Context, schema string) storage.AIConfig {
	var global map[string]string
	if m.reg != nil {
		global = m.reg.GetAllGlobalSettings(ctx)
	}
	return m.AIDefaultsWith(schema, global)
}

// AIDefaultsWith layers already loaded global settings on top of the env
// defaults, for callers that must not mistake a failed read for no settings.
// A nil map leaves the env defaults untouched.
func (m *Manager) AIDefaultsWith(schema string, g map[string]string) storage.AIConfig {
	m.mu.RLock()
	base := storage.AIConfig{}
	if cb := m.callbacksForLocked(schema); cb != nil {
		base = cb.AIDefaults
	}
	m.mu.RUnlock()
	base = base.Clone()

	if g == nil {
		return base
	}
	// Comma-ok presence check (not !=""): a row written by the admin with
	// an empty value should clear the env default, otherwise the precedence
	// `tenant.settings -> global -> env` is broken (an explicit blank in
	// global would silently fall through to env).
	if v, ok := g["ai_provider"]; ok {
		base.Provider = v
	}
	if base.Provider == "" {
		base.Provider = ai.ProviderGemini
	}
	if v, ok := g["ai_max_output_tokens"]; ok {
		if v == "" {
			base.MaxOutputTokens = 0
		} else if n, err := strconv.Atoi(v); err == nil {
			base.MaxOutputTokens = n
		}
	} else if v, ok := g["gemini_max_tokens"]; ok {
		if v == "" {
			base.MaxOutputTokens = 0
		} else if n, err := strconv.Atoi(v); err == nil {
			base.MaxOutputTokens = n
		}
	}
	for _, descriptor := range ai.ProviderDescriptors() {
		settings := base.SettingsFor(descriptor.ID)
		if v, ok := g[descriptor.ID+"_api_key"]; ok {
			settings.APIKey = v
		}
		if v, ok := g[descriptor.ID+"_model"]; ok {
			settings.Model = v
		}
		if v, ok := g[descriptor.ID+"_reasoning_effort"]; ok {
			settings.ReasoningEffort = v
		}
		base.SetSettingsFor(descriptor.ID, settings)
	}
	return base
}

// AllDBs returns a snapshot of all registered schema→DB pairs.
func (m *Manager) AllDBs() map[string]*storage.DB {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]*storage.DB, len(m.tenants))
	for schema, e := range m.tenants {
		out[schema] = e.db
	}
	return out
}

// ActiveDBs returns cached pools that are still authorized by current ACTIVE
// registry metadata. A cached pool is a resource optimization, never an
// authorization grant. Registry errors and metadata drift fail closed.
func (m *Manager) ActiveDBs(ctx context.Context) map[string]*storage.DB {
	if !m.isolationEnabled {
		m.mu.RLock()
		if m.legacyMode && m.legacyDB != nil {
			db := m.legacyDB
			m.mu.RUnlock()
			return map[string]*storage.DB{"health": db}
		}
		m.mu.RUnlock()
		return m.AllDBs()
	}
	type candidate struct {
		db                *storage.DB
		schemaName        string
		tenantID          uuid.UUID
		dbRole            string
		credentialVersion int
		contractVersion   int
		contractChecksum  string
	}
	m.mu.RLock()
	candidates := make(map[string]candidate, len(m.tenants))
	for schema, e := range m.tenants {
		candidates[schema] = candidate{db: e.db, schemaName: e.schemaName, tenantID: e.tenantID, dbRole: e.dbRole, credentialVersion: e.credentialVersion, contractVersion: e.contractVersion, contractChecksum: e.contractChecksum}
	}
	m.mu.RUnlock()
	active := make(map[string]*storage.DB, len(candidates))
	for schema, cached := range candidates {
		user, err := m.metadata.GetBySchema(ctx, schema)
		if err != nil || user.ProvisioningState != registry.ProvisioningStateActive || !user.DBIsolationReady || user.SchemaName != schema || user.SchemaName != cached.schemaName || user.TenantID != cached.tenantID || user.DBRole != cached.dbRole || user.DBCredentialVersion != cached.credentialVersion || user.SchemaContractVersion != cached.contractVersion || user.SchemaContractChecksum != cached.contractChecksum || user.SchemaContractVersion != storage.SchemaContractVersion || user.SchemaContractChecksum != storage.SchemaContractChecksum() {
			continue
		}
		active[schema] = cached.db
	}
	return active
}

// Close shuts down all tenant DB pools.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	closed := map[*storage.DB]struct{}{}
	for _, e := range m.tenants {
		closed[e.db] = struct{}{}
	}
	if m.legacyDB != nil {
		closed[m.legacyDB] = struct{}{}
	}
	for _, pending := range m.operations {
		pending.cancel()
	}
	m.tenants = make(map[string]*entry)
	m.mu.Unlock()
	for db := range closed {
		m.closeDB(db)
	}
}
