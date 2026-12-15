package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/health"
)

type LabDecision struct {
	At      time.Time `json:"at"`
	Slot    string    `json:"slot"`
	Event   string    `json:"event"`
	Reason  string    `json:"reason"`
	Trigger string    `json:"trigger"`
}
type labBaseline struct {
	Event  string
	Groups map[string]string
	Values map[string]int
	Period string
	At     time.Time
}

func labDigest(v any) string { b, _ := json.Marshal(v); return fmt.Sprintf("%x", sha256.Sum256(b)) }
func eventGroup(f health.DailyInsightNarrativeFact) string {
	switch {
	case f.HasPersonalPattern:
		return "pattern"
	case f.ID == "recent_workout" || strings.HasPrefix(f.ID, "today_workout_"):
		return "workout"
	case f.ID == "today_steps" || f.ID == "today_load":
		return "activity"
	case f.ID == "today_stress" || f.ID == "today_rest":
		return "stress"
	case f.ID == "morning_comparison":
		return "recovery"
	case f.ID == "today_energy_change" || f.ID == "today_energy_path":
		return "energy"
	}
	switch f.Domain {
	case "sleep", "recovery", "energy", "activity":
		return f.Domain
	}
	return ""
}
func labState(in health.AIInsightInput, now time.Time) *labBaseline {
	b := &labBaseline{Groups: map[string]string{}, Values: map[string]int{}, Period: in.DayPart, At: now}
	groups := map[string][]string{}
	for _, f := range in.Facts {
		group := eventGroup(f)
		if group == "" || !f.Fresh {
			continue
		}
		groups[group] = append(groups[group], labDigest(f))
		if (f.ID == "today_steps" || f.ID == "energy_authoritative_state") && len(f.DisplayValues) > 0 {
			if n, err := strconv.Atoi(f.DisplayValues[0]); err == nil {
				b.Values[group] = n
			}
		}
	}
	for group, facts := range groups {
		slices.Sort(facts)
		b.Groups[group] = labDigest(facts)
	}
	return b
}
func (c InsightLabConfig) decide(slot string, old, cur *labBaseline) LabDecision {
	d := LabDecision{At: cur.At, Slot: slot, Reason: "unchanged"}
	if old == nil {
		old = &labBaseline{}
	}
	for _, event := range []string{"workout", "evening", "morning", "sleep", "recovery", "stress", "pattern", "energy", "activity"} {
		if slot != "overall" && slot != event {
			continue
		}
		if event == "morning" || event == "evening" {
			if cur.Period != event || old.Period == event {
				continue
			}
		} else if cur.Groups[event] == old.Groups[event] && !(slot == event && old.At.IsZero()) {
			continue
		}
		r := c.rule(event)
		if !r.Enabled || slot == "overall" && !r.Overall {
			if d.Event == "" {
				d.Event = event
				d.Reason = "disabled"
			}
			continue
		}
		if x, ok := cur.Values[event]; ok {
			if y, ok := old.Values[event]; ok && math.Abs(float64(x)-float64(y)) < float64(r.Threshold) {
				if d.Reason != "interval" {
					d.Event = event
					d.Reason = "below_threshold"
				}
				continue
			}
		}
		d.Event = event
		if cur.At.Before(old.At.Add(time.Duration(r.Minutes) * time.Minute)) {
			d.Reason = "interval"
			continue
		}
		d.Reason = "generate"
		return d
	}
	return d
}

// The baseline travels with the accepted narrative under the same lease.
func baselineOf(entry DailyInsightNarrativeSlot) *labBaseline {
	var previous struct {
		Lab *labBaseline `json:"lab"`
	}
	if json.Unmarshal(entry.Narrative, &previous) != nil {
		return nil
	}
	return previous.Lab
}
func (s *DB) labDecision(ctx context.Context, date, lang string, d LabDecision) {
	a := s.journalAccess.Load()
	if a == nil || !a.verify(ctx) {
		return
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return
	}
	id, err := uuid.NewV7()
	if err != nil {
		return
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO ai_insight_attempts(id,run_id,number,started_at,date,lang,slot,outcome,reason,payload)
 SELECT $1,$1,1,$2,$3,$4,$5,'decision',$6,$7::jsonb WHERE
 (SELECT (payload - 'at' - 'trigger') FROM ai_insight_attempts WHERE outcome='decision' AND date=$3 AND lang=$4 AND slot=$5 ORDER BY started_at DESC LIMIT 1)
 IS DISTINCT FROM ($7::jsonb - 'at' - 'trigger')`, id, d.At, date, lang, d.Slot, d.Reason, string(raw))
	if err != nil {
		journalFailure()
	}
}
func limitLabHistory(in health.AIInsightInput, days int) health.AIInsightInput {
	if days < 1 || days >= 7 {
		return in
	}
	first := subtractDays(in.Date, days-1)
	facts := make([]health.DailyInsightNarrativeFact, 0, len(in.Facts))
	for _, f := range in.Facts {
		if strings.HasPrefix(f.ID, "history_") && len(f.ID) >= 10 && f.ID[len(f.ID)-10:] < first {
			continue
		}
		if strings.HasPrefix(f.ID, "prior_workout_") && strings.TrimPrefix(f.Meaning, "completed session on ") < first {
			continue
		}
		if f.ID == "weekly_history" {
			var lines []string
			for _, line := range strings.Split(f.Statement, "; ") {
				if line >= first {
					lines = append(lines, line)
				}
			}
			f.Statement = strings.Join(lines, "; ")
			f.Window = "recent local dates"
		}
		facts = append(facts, f)
	}
	in.Facts = facts
	in.PreviousHeadlines = in.PreviousHeadlines[:min(days, len(in.PreviousHeadlines))]
	in.RecentTopics = in.RecentTopics[:min(days, len(in.RecentTopics))]
	return in
}

func (s *DB) InsightMaterial(cfg AIConfig, snap *health.DailyInsightSnapshot, in health.AIInsightInput) health.AIInsightInput {
	if cfg.labActive() && in.Slot == "overall" && cfg.lab.rule("pattern").Enabled && cfg.lab.rule("pattern").Overall {
		return s.WithPatterns(snap, in)
	}
	return in
}
func (s *DB) labCurrent(ctx context.Context, cfg AIConfig) bool {
	a := s.journalAccess.Load()
	if a == nil || !a.verify(ctx) {
		return false
	}
	c, k, err := s.labSettings(ctx, cfg)
	return err == nil && c.Enabled && labDigest(c) == labDigest(cfg.lab) && labDigest(k) == labDigest(cfg.labKeys)
}

// InsightDecision gives readers and writers the same terminal fallback while
// a slot has no reason to generate. Never render an obsolete evidence hash.
func (cfg AIConfig) InsightDecision(in health.AIInsightInput, e DailyInsightNarrativeSlot, now time.Time) LabDecision {
	d := LabDecision{At: now, Slot: in.Slot, Reason: "generate"}
	if !cfg.labActive() {
		return d
	}
	fp := AIInsightGenerationFingerprint(cfg, in.Locale)
	if e.GenerationState == DailyInsightStateReady && e.NarrativeInputHash == e.MaterialInputHash && e.ProviderFingerprint == fp && e.MaterialInputHash == health.AIInsightInputHash(in) {
		return d
	}
	old, cur := baselineOf(e), labState(in, now)
	d = cfg.lab.decide(in.Slot, old, cur)
	if e.ProviderFingerprint != "" && e.ProviderFingerprint != fp && d.Reason == "unchanged" && (in.Slot == "overall" || cfg.lab.rule(in.Slot).Enabled) {
		d.Event = cfg.lab.applicableEvent(in.Slot, old, cur)
		if d.Event != "" {
			d.Reason = "generate"
		} else {
			d.Reason = "disabled"
		}
	}
	return d
}

// Compare transitions with the proposed energy rule. This is not an estimate
// of paid calls: domain eligibility, other events and retries are excluded.
type LabSimulation struct {
	Days     int `json:"days"`
	Changes  int `json:"changes"`
	Selected int `json:"selected"`
}

func (s *DB) simulateEnergy(ctx context.Context, c InsightLabConfig, date string) (LabSimulation, error) {
	var sim LabSimulation
	rows, err := s.pool.Query(ctx, `SELECT date,ts_bucket,bank,formula_version FROM `+s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1")+`
 WHERE date BETWEEN $1 AND $2 AND bank BETWEEN 0 AND 100 AND NOT ('backfilled'=ANY(flags)) AND ts_bucket<=now() ORDER BY date,ts_bucket`, subtractDays(date, 9), date)
	if err != nil {
		return sim, err
	}
	defer rows.Close()
	var lastDay string
	var lastVersion, lastBank int
	var accepted *labBaseline
	for rows.Next() {
		var day string
		var at time.Time
		var bank, version int
		if err = rows.Scan(&day, &at, &bank, &version); err != nil {
			return sim, err
		}
		if day != lastDay {
			sim.Days++
			accepted = nil
		} else if version != lastVersion {
			accepted = nil
		} else if bank == lastBank {
			continue
		}
		lastDay, lastVersion, lastBank = day, version, bank
		sim.Changes++
		current := &labBaseline{At: at, Groups: map[string]string{"energy": strconv.Itoa(bank)}, Values: map[string]int{"energy": bank}}
		if c.decide("energy", accepted, current).Reason == "generate" {
			sim.Selected++
			accepted = current
		}
	}
	return sim, rows.Err()
}

func (c InsightLabConfig) workoutDecision(now, last time.Time, hash string) LabDecision {
	d := c.decide("workout", &labBaseline{At: last}, &labBaseline{At: now, Groups: map[string]string{"workout": hash}})
	d.Trigger = "session"
	return d
}

func (c InsightLabConfig) applicableEvent(slot string, old, cur *labBaseline) string {
	if slot != "overall" {
		return slot
	}
	if old != nil {
		if r := c.rule(old.Event); r.Enabled && r.Overall {
			return old.Event
		}
	}
	return c.decide(slot, nil, cur).Event
}
