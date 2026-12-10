package storage

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// RolloutNode names a publication/switch participant. Only "sleep" exists;
// other nodes need a separate decision.
type RolloutNode string

const RolloutNodeSleep RolloutNode = "sleep"

// RolloutMode is the tenant-level mode of a node.
type RolloutMode string

const (
	RolloutModeOff     RolloutMode = "off"
	RolloutModePrepare RolloutMode = "prepare"
	RolloutModeServe   RolloutMode = "serve"
)

// ServingPath labels the paths of the sleep dates a response actually used.
type ServingPath string

const (
	ServingPathServed     ServingPath = "served"
	ServingPathProjection ServingPath = "projection"
	ServingPathLegacy     ServingPath = "legacy"
	ServingPathMixed      ServingPath = "mixed"
)

var ErrUnknownRolloutNode = errors.New("unknown rollout node")

type RolloutPublication struct {
	Node     RolloutNode     `json:"node"`
	Tenant   uuid.UUID       `json:"tenant"`
	Active   bool            `json:"active"`
	From     string          `json:"from"`
	Through  string          `json:"through"`
	Boundary int64           `json:"boundary"` // sleep: packet sequence
	Evidence string          `json:"evidence"`
	Detail   json.RawMessage `json:"detail,omitempty"` // node specific; sleep: Projection
}

type RolloutAudit struct {
	Node     RolloutNode     `json:"node"`
	Tenant   uuid.UUID       `json:"tenant"`
	From     string          `json:"from"`
	Through  string          `json:"through"`
	Evidence string          `json:"evidence"` // what the operator passes to Switch
	Ready    bool            `json:"ready"`    // the node's switch predicate
	Reasons  []string        `json:"reasons,omitempty"`
	Report   json.RawMessage `json:"report,omitempty"` // full node report (sleep: SleepRolloutAudit)
	Diff     *OracleDiff     `json:"diff,omitempty"`   // typed oracle comparison by key, when the node has one
}

type RolloutTransition struct {
	Node   RolloutNode `json:"node"`
	Tenant uuid.UUID   `json:"tenant"`
	From   RolloutMode `json:"from"`
	To     RolloutMode `json:"to"`
	// Kind is empty for a mode switch; RolloutOrdinaryReadsKind marks the
	// return to ordinary reads, which keeps the mode.
	Kind          string             `json:"kind,omitempty"`
	WindowFrom    string             `json:"window_from"`
	WindowThrough string             `json:"window_through"`
	Evidence      string             `json:"evidence"`
	Publication   RolloutPublication `json:"publication"`
	At            time.Time          `json:"at"`
}

type RolloutProducer interface {
	Node() RolloutNode
	ProcessKey(db *DB) bool                                                          // key 1: process
	Mode(ctx context.Context, q ContractCatalog) (RolloutMode, error)                // key 2a: tenant
	Publication(ctx context.Context, q ContractCatalog) (*RolloutPublication, error) // key 2b
	Audit(ctx context.Context, db *DB, tenant uuid.UUID, from, through string) (RolloutAudit, error)
	Switch(ctx context.Context, db *DB, tenant uuid.UUID, from, through, evidence string, active bool) (RolloutPublication, error)
}

// The registry stays package-private; SwitchRollout and AuditRollout are the
// only operations exported from the package.
var rolloutProducers = map[RolloutNode]RolloutProducer{RolloutNodeSleep: sleepRolloutProducer{}}

func rolloutProducer(node RolloutNode) (RolloutProducer, error) {
	producer, ok := rolloutProducers[node]
	if !ok {
		return nil, ErrUnknownRolloutNode
	}
	return producer, nil
}

// SwitchRollout is the single exported switching operation; the CLI calls it.
func (s *DB) SwitchRollout(ctx context.Context, node RolloutNode, tenant uuid.UUID, from, through, evidence string, active bool) (RolloutPublication, error) {
	producer, err := rolloutProducer(node)
	if err != nil {
		return RolloutPublication{}, err
	}
	return producer.Switch(ctx, s, tenant, from, through, evidence, active)
}

// AuditRollout runs the node's read-only audit.
func (s *DB) AuditRollout(ctx context.Context, node RolloutNode, tenant uuid.UUID, from, through string) (RolloutAudit, error) {
	producer, err := rolloutProducer(node)
	if err != nil {
		return RolloutAudit{}, err
	}
	return producer.Audit(ctx, s, tenant, from, through)
}

// ServingTrace records the path of each date used by the branch and snapshot
// that produced a response. There is no separate predicting read.
type ServingTrace struct {
	Node RolloutNode
	Path ServingPath // derived from Dates; legacy when nothing is marked
	// Dates maps a date to the path of its value. For windowed readers it is a
	// superset: every date loaded into the reader window is marked, including
	// dates a calculation later discards, so Path may be mixed when only legacy
	// values were used.
	Dates       map[string]ServingPath
	Publication *RolloutPublication

	mu sync.Mutex
}

// Mark records the path that produced the value of one used sleep date. A nil
// trace ignores the call, so readers outside a rollout snapshot need no check.
func (t *ServingTrace) Mark(date string, path ServingPath) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Dates == nil {
		t.Dates = make(map[string]ServingPath)
	}
	t.Dates[date] = path
	t.Path = derivedServingPath(t.Dates)
}

func derivedServingPath(dates map[string]ServingPath) ServingPath {
	var path ServingPath
	for _, p := range dates {
		if path != "" && p != path {
			return ServingPathMixed
		}
		path = p
	}
	if path == "" {
		return ServingPathLegacy
	}
	return path
}

const rolloutTransitionSettingPrefix = "rollout_transition_v1:"

// recordRolloutTransition upserts the latest transition of the node inside the
// switching transaction, before its Commit. A history table needs a schema
// contract and is deferred.
func recordRolloutTransition(ctx context.Context, tx pgx.Tx, t RolloutTransition) error {
	raw, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO settings(key,value) VALUES ($1,$2)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value,updated_at=NOW()::text`,
		rolloutTransitionSettingPrefix+string(t.Node), string(raw))
	return err
}
