package storage

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const planInputsHashPrefix = "daily-plan-v1:"

// PlanInputsHash binds a complete atomically-written AI bundle to the
// deterministic decision it explains without requiring a schema migration.
func PlanInputsHash(decisionID, bundleHash string) string {
	return planInputsHashPrefix + decisionID + ":" + bundleHash
}

// PlanMatchesDecision treats legacy and differently-versioned bundles as
// stale. They can remain available to old report consumers but never become
// an actionable plan for a new native client.
func PlanMatchesDecision(inputsHash, decisionID string) bool {
	return decisionID != "" && strings.HasPrefix(inputsHash, planInputsHashPrefix+decisionID+":")
}

var requiredAIBundleBlocks = []string{
	"SYNTHESIS",
	"SLEEP",
	"YESTERDAY",
	"RECOVERY",
	"ENERGY",
	"RECOMMENDATION",
}

// serverAIBundleBlocks are never empty; the others are notes, and a note may have
// nothing to add.
var serverAIBundleBlocks = []string{"SYNTHESIS", "RECOMMENDATION"}

type aiBundleTransaction interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Commit(context.Context) error
}

// AIBlock holds cached narrative text for a single (date, lang, block)
// triple. AI insight v2 writes a complete five-block bundle atomically.
// Historical leaf blocks remain readable as a compatibility fallback until
// a synthesis exists.
type AIBlock struct {
	Block      string
	Text       string
	InputsHash string
	UpdatedAt  time.Time
}

// EnsureAIBriefingBlocksTable creates the AI cache. Called on startup alongside
// EnsureAIBriefingsTable. SYNTHESIS is the v2 source of truth; the existing
// block-shaped table avoids a schema migration and preserves rollback data.
//
// Also runs a one-shot migration: existing ai_briefings.insight blobs are
// split by SLEEP/YESTERDAY/RECOVERY/RECOMMENDATION headers and inserted as
// per-block rows with inputs_hash='legacy'. Idempotent — ON CONFLICT DO
// NOTHING ensures re-runs don't overwrite freshly-generated blocks. The
// 'legacy' sentinel never matches a real hash, so the next briefing tick
// regenerates blocks naturally as their inputs change.
func (s *DB) EnsureAIBriefingBlocksTable() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := s.EnsureAIBriefingBlocksTableContext(ctx); err != nil {
		log.Printf("EnsureAIBriefingBlocksTable: %v", err)
	}
}

func (s *DB) EnsureAIBriefingBlocksTableContext(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS ai_briefing_blocks (
			date         TEXT NOT NULL,
			lang         TEXT NOT NULL,
			block        TEXT NOT NULL,
			text         TEXT NOT NULL,
			inputs_hash  TEXT NOT NULL,
			created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (date, lang, block)
		)
	`); err != nil {
		return err
	}
	return s.migrateLegacyAIBriefings(ctx)
}

// migrateLegacyAIBriefings copies any ai_briefings rows that don't yet have
// matching per-block rows. Skips rows with empty lang (legacy pre-i18n
// inserts) — they predate the new orchestrator's lang requirement.
func (s *DB) migrateLegacyAIBriefings(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `
		SELECT date, lang, insight FROM ai_briefings
		 WHERE insight <> '' AND lang <> ''`)
	if err != nil {
		return err
	}
	type row struct{ date, lang, insight string }
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.date, &r.lang, &r.insight); err != nil {
			rows.Close()
			return err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, r := range batch {
		blocks := splitLegacyBriefing(r.insight)
		for block, text := range blocks {
			if text == "" {
				continue
			}
			if _, err := s.pool.Exec(ctx, `
				INSERT INTO ai_briefing_blocks (date, lang, block, text, inputs_hash, created_at)
				VALUES ($1, $2, $3, $4, 'legacy', NOW())
				ON CONFLICT (date, lang, block) DO NOTHING`,
				r.date, r.lang, block, text); err != nil {
				return err
			}
		}
	}
	return nil
}

// splitLegacyBriefing parses the joined Gemini blob using the same header
// recognition as the now-deleted notify/aiparse.go. Headers: SLEEP /
// YESTERDAY / RECOVERY / RECOMMENDATION (en + ru/sr equivalents,
// case-insensitive on a trimmed line).
func splitLegacyBriefing(text string) map[string]string {
	headerTokens := map[string][]string{
		"SLEEP":          {"sleep", "сон", "san"},
		"YESTERDAY":      {"yesterday", "вчера", "juče", "juce"},
		"RECOVERY":       {"recovery", "восстановление", "oporavak"},
		"RECOMMENDATION": {"recommendation", "рекомендация", "preporuka"},
	}
	headerKey := func(line string) string {
		l := strings.TrimSpace(line)
		l = strings.Trim(l, ":：—-•")
		l = strings.ToLower(strings.TrimSpace(l))
		if l == "" || len(l) > 30 {
			return ""
		}
		for k, toks := range headerTokens {
			for _, t := range toks {
				if l == t {
					return k
				}
			}
		}
		return ""
	}

	out := map[string]string{}
	current := ""
	var buf strings.Builder
	flush := func() {
		body := strings.TrimSpace(buf.String())
		buf.Reset()
		if current == "" || body == "" {
			return
		}
		out[current] = body
	}
	for _, line := range strings.Split(text, "\n") {
		if k := headerKey(line); k != "" {
			flush()
			current = k
			continue
		}
		if current == "" {
			continue
		}
		buf.WriteString(line)
		buf.WriteByte('\n')
	}
	flush()
	return out
}

// GetAIBlock returns the cached block for (date, lang, block) or nil.
func (s *DB) GetAIBlock(date, lang, block string) *AIBlock {
	ctx, cancel := queryCtx()
	defer cancel()
	var b AIBlock
	b.Block = block
	err := s.pool.QueryRow(ctx,
		`SELECT text, inputs_hash, created_at FROM ai_briefing_blocks
		  WHERE date = $1 AND lang = $2 AND block = $3`,
		date, lang, block).Scan(&b.Text, &b.InputsHash, &b.UpdatedAt)
	if err != nil {
		return nil
	}
	return &b
}

// SaveAIBlock upserts one block.
func (s *DB) SaveAIBlock(date, lang, block, text, inputsHash string) error {
	ctx, cancel := queryCtx()
	defer cancel()
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ai_briefing_blocks (date, lang, block, text, inputs_hash, created_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (date, lang, block) DO UPDATE
			SET text = excluded.text,
			    inputs_hash = excluded.inputs_hash,
			    created_at = NOW()
	`, date, lang, block, text, inputsHash)
	return err
}

// SaveAIBundle replaces one complete five-block generation atomically. A
// validation error or failed write leaves the previous aligned bundle intact.
func (s *DB) SaveAIBundle(date, lang string, blocks map[string]string, inputsHash string) error {
	if err := validateAIBundle(blocks); err != nil {
		return err
	}

	ctx, cancel := queryCtx()
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck -- rollback after commit is harmless
	return saveAIBundleInTransaction(ctx, tx, date, lang, blocks, inputsHash)
}

func validateAIBundle(blocks map[string]string) error {
	for _, block := range serverAIBundleBlocks {
		if strings.TrimSpace(blocks[block]) == "" {
			return fmt.Errorf("AI bundle missing %s", block)
		}
	}
	return nil
}

func saveAIBundleInTransaction(
	ctx context.Context,
	tx aiBundleTransaction,
	date, lang string,
	blocks map[string]string,
	inputsHash string,
) error {
	for _, block := range requiredAIBundleBlocks {
		if _, err := tx.Exec(ctx, `
			INSERT INTO ai_briefing_blocks (date, lang, block, text, inputs_hash, created_at)
			VALUES ($1, $2, $3, $4, $5, NOW())
			ON CONFLICT (date, lang, block) DO UPDATE
				SET text = excluded.text,
				    inputs_hash = excluded.inputs_hash,
				    created_at = NOW()
		`, date, lang, block, blocks[block], inputsHash); err != nil {
			return fmt.Errorf("save AI bundle %s: %w", block, err)
		}
	}
	return tx.Commit(ctx)
}

// GetAIBlocks returns the canonical text view for (date, lang). SYNTHESIS
// suppresses historical leaf rows; without it the old blocks are returned for
// compatibility with cached pre-v2 reports.
func (s *DB) GetAIBlocks(date, lang string) map[string]string {
	return canonicalAIBlockTexts(s.GetAIBlocksFull(date, lang))
}

func canonicalAIBlockTexts(full map[string]*AIBlock) map[string]string {
	if synthesis := full["SYNTHESIS"]; synthesis != nil && strings.TrimSpace(synthesis.Text) != "" {
		out := map[string]string{"SYNTHESIS": synthesis.Text}
		for key, block := range full {
			if key == "SYNTHESIS" || block == nil {
				continue
			}
			// New structured bundles save all sibling rows with the same exact
			// evidence + generation fingerprint hash. Old v2 SYNTHESIS rows can
			// coexist with stale legacy leaves; those must remain suppressed.
			if block.InputsHash == synthesis.InputsHash && strings.TrimSpace(block.Text) != "" {
				out[key] = block.Text
			}
		}
		return out
	}
	out := make(map[string]string, len(full))
	for k, v := range full {
		out[k] = v.Text
	}
	return out
}

// GetAIBlocksFull returns every stored row including inputs_hash. Always
// returns an initialized map (empty on database error, which is logged).
// Callers that would spend a provider call on a cache miss must use
// GetAIBlocksFullStrict so a read failure is not mistaken for a miss.
func (s *DB) GetAIBlocksFull(date, lang string) map[string]*AIBlock {
	out, err := s.GetAIBlocksFullStrict(date, lang)
	if err != nil {
		log.Printf("GetAIBlocksFull %s/%s: %v", date, lang, err)
		return make(map[string]*AIBlock)
	}
	return out
}

// GetAIBlocksFullStrict is GetAIBlocksFull with the database error returned.
func (s *DB) GetAIBlocksFullStrict(date, lang string) (map[string]*AIBlock, error) {
	out := make(map[string]*AIBlock)
	ctx, cancel := queryCtx()
	defer cancel()
	rows, err := s.pool.Query(ctx,
		`SELECT block, text, inputs_hash, created_at FROM ai_briefing_blocks WHERE date = $1 AND lang = $2 AND block NOT LIKE 'WORKOUT:%' AND block NOT LIKE 'NOTE:%'`,
		date, lang)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		b := &AIBlock{}
		if err := rows.Scan(&b.Block, &b.Text, &b.InputsHash, &b.UpdatedAt); err == nil {
			out[b.Block] = b
		}
	}
	if err := rows.Err(); err != nil {
		// A truncated block set would look like a cache miss and trigger a
		// paid regeneration; report it as unreadable instead.
		return nil, err
	}
	return out, nil
}

// GetAIInsightCombined returns SYNTHESIS directly when present. For dates that
// have not regenerated under v2, it joins the four historical blocks so
// dashboard and MCP clients keep working during rollout and rollback.
func (s *DB) GetAIInsightCombined(date, lang string) string {
	return CombineAIBlocks(s.GetAIBlocks(date, lang))
}

// CombineAIBlocks turns canonical AI blocks into the legacy combined
// representation. It is kept separate from database access so callers can
// safely omit stale action blocks before serving an older client.
func CombineAIBlocks(blocks map[string]string) string {
	if len(blocks) == 0 {
		return ""
	}
	// AI insight v2 stores one validated explanation. Once present it is the
	// canonical narrative; legacy leaf rows remain only as rollback data and
	// must not leak back into current clients.
	if synthesis := strings.TrimSpace(blocks["SYNTHESIS"]); synthesis != "" {
		return synthesis
	}
	order := []string{"SLEEP", "YESTERDAY", "RECOVERY", "RECOMMENDATION"}
	seen := map[string]bool{}
	var sb strings.Builder
	for _, k := range order {
		if t := blocks[k]; t != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n\n")
			}
			sb.WriteString(k)
			sb.WriteByte('\n')
			sb.WriteString(strings.TrimSpace(t))
			seen[k] = true
		}
	}
	// Surface any unexpected block names appended at the end (defensive).
	extras := make([]string, 0)
	for k := range blocks {
		if !seen[k] {
			extras = append(extras, k)
		}
	}
	sort.Strings(extras)
	for _, k := range extras {
		sb.WriteString("\n\n")
		sb.WriteString(k)
		sb.WriteByte('\n')
		sb.WriteString(strings.TrimSpace(blocks[k]))
	}
	return sb.String()
}

// GetPreviousAIBriefing returns display-only prose from the latest cached day.
// It does not authorize that day's action for the current decision.
func (s *DB) GetPreviousAIBriefing(lang, throughDate string) (string, string, *time.Time, error) {
	ctx, cancel := queryCtx()
	defer cancel()
	var date string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(MAX(date),'') FROM ai_briefing_blocks WHERE lang=$1 AND date<=$2 AND block='SYNTHESIS' AND text<>''`, lang, throughDate).Scan(&date); err != nil {
		return "", "", nil, err
	}
	if date == "" {
		return "", "", nil, nil
	}
	full := s.GetAIBlocksFull(date, lang)
	synthesis := full["SYNTHESIS"]
	if synthesis == nil || strings.TrimSpace(synthesis.Text) == "" {
		return "", "", nil, nil
	}
	return date, synthesis.Text, &synthesis.UpdatedAt, nil
}
