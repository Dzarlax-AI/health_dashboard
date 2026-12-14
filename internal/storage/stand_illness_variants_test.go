//go:build stand

package storage

import (
	"context"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// Supply the same eligible observations as the released illness reader.
// The stand macro owns every experimental policy and its score.
func standNightCandidates(t *testing.T, ctx context.Context, db *DB, ns *NightSeries, start, end, policy string) map[[2]string]illnessChannelRow {
	t.Helper()
	results := map[[2]string]illnessChannelRow{}
	var inputs []map[string]any
	for d := end; d >= start; d = subtractDays(d, 1) {
		for _, c := range []struct{ key, channel, metric, unit string }{
			{"rhr", health.NightChannelHR, "resting_heart_rate", "bpm"},
			{"hrv", health.NightChannelHRV, "heart_rate_variability", "ms"},
		} {
			r := nightChannelRow(ns, d, c.channel, c.key, c.metric, c.unit)
			results[[2]string{d, c.key}] = r
			if !r.ChOK || r.ChZ == nil {
				continue
			}
			vals := make([]float64, len(r.ChDates))
			for j, date := range r.ChDates {
				vals[j] = ns.Observation(date, c.channel).Value
			}
			inputs = append(inputs, map[string]any{"day": d, "key": c.key, "cohort": ns.Observation(d, c.channel).Cohort(), "dates": r.ChDates, "vals": vals, "n": r.ChN, "observed": r.ChToday, "z": *r.ChZ})
		}
	}
	if len(inputs) == 0 {
		return results
	}
	payload, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal("stand candidate encoding")
	}
	sql := `with source_rows as (select $2::text as policy,x.* from jsonb_to_recordset($1::jsonb) x(day date,key text,cohort text,dates text[],vals float8[],n integer,observed float8,z float8)) ` +
		"select * from (" + dbtmetrics.StandIllnessNightSQL("source_rows") + ") as candidates"
	rows, err := db.pool.Query(ctx, sql, json.RawMessage(payload), policy)
	if err != nil {
		t.Fatalf("stand candidate query: %T", err)
	}
	defer rows.Close()
	seen := map[[2]string]bool{}
	for rows.Next() {
		var k [2]string
		var z *float64
		var measured, original float64
		if rows.Scan(&k[0], &k[1], &measured, &original, &z) != nil {
			t.Fatal("stand candidate scan")
		}
		r, ok := results[k]
		if !ok || !r.ChOK || seen[k] {
			t.Fatal("invalid stand candidate key")
		}
		if measured != r.ChToday || original != *r.ChZ {
			t.Fatal("candidate changed measured evidence")
		}
		seen[k] = true
		if z == nil {
			reason := health.NightBaselineCohortWarming
			r.ChOK = false
			r.ChReason = &reason
		}
		r.ChZ = z
		results[k] = r
	}
	if rows.Err() != nil || len(seen) != len(inputs) {
		t.Fatal("incomplete stand candidates")
	}
	return results
}

func (p *standIllness) compareVariants(t *testing.T, ctx context.Context, db *DB, runs []standNightRun, dates []string, nights map[string]*readinessNightRow, sparse, seven, moderate bool) {
	var control map[string]*health.IllnessSuspicion
	policies := []string{"control", "leave-one", "min14", "pair", "min14-pair"}
	if sparse {
		policies = []string{"control", "joint", "majority", "joint-majority", "bounded-mad"}
	}
	if seven && sparse {
		policies = append(policies, "matched-seven", "joint-seven")
	} else if seven {
		policies = []string{"control", "matched-seven", "joint-seven"}
	}
	var baseline []standNightResult
	if moderate {
		policies = []string{"control", "joint-seven"}
	}
	for _, policy := range policies {
		var paired []standMorningPair
		q := *p
		q.verifyLive = moderate && policy == "control"
		q.reference = map[string]*health.IllnessSuspicion{}
		q.inputs = maps.Clone(p.inputs)
		totals := map[string]*standGates{}
		rates := map[string][]float64{}
		for _, run := range runs {
			group, _, _ := strings.Cut(run.Name, "-")
			ns := &NightSeries{nights: maps.Clone(nights)}
			removed := map[string]bool{}
			for _, d := range run.Removed {
				delete(ns.nights, d)
				removed[d] = true
			}
			if run.Name == "T8" {
				standChangeDevice(ns, dates)
			}
			candidates := standNightCandidates(t, ctx, db, ns, subtractDays(dates[0], illnessObjectiveLookbackDays), dates[len(dates)-1], policy)
			cache := map[string][]illnessChannelRow{}
			for day, channels := range q.other {
				for _, r := range channels {
					if r.Key == "rhr" || r.Key == "hrv" {
						r = candidates[[2]string{day, r.Key}]
					}
					cache[day] = append(cache[day], r)
				}
			}
			if totals[group] == nil {
				totals[group] = &standGates{}
			}
			g := totals[group]
			before := *g
			for dayID, d := range dates {
				var rows []illnessChannelRow
				for i := 0; i < illnessObjectiveLookbackDays; i++ {
					for _, r := range cache[subtractDays(d, i)] {
						if i == 0 || r.Key != "sleep" {
							rows = append(rows, r)
						}
					}
				}
				result := q.classify(t, ctx, db, d, rows, g, run.Name == "full", removed[d])
				if seven {
					if policy == "control" {
						baseline = append(baseline, result)
					} else if policy == "joint-seven" || policy == "matched-seven" {
						raw := baseline[len(paired)]
						paired = append(paired, standMorningPair{group, dayID, raw.Level, raw.HR, raw.HRV, result.Level, result.HR, result.HRV, raw.Signals, result.Signals, raw.LiveLevel, raw.LiveHR, raw.LiveHRV})
					}
				}
			}
			if run.Name == "full" {
				if policy == "control" {
					control = q.reference
				}
				lost, added, lowered := 0, 0, 0
				cap := func(c string) bool { return c == "moderate" || c == "high" }
				for _, d := range dates {
					old, now := control[d].Confidence, q.reference[d].Confidence
					if cap(old) && !cap(now) {
						lost++
					}
					if !cap(old) && cap(now) {
						added++
					}
					if old == "high" && now != "high" {
						lowered++
					}
				}
				t.Logf("reference %s lost=%d added=%d highLowered=%d", policy, lost, added, lowered)
			}
			if n := g.Measured - before.Measured; n > 0 {
				rates[group] = append(rates[group], 100*float64(g.SupportNear-before.SupportNear)/float64(n))
			}
		}
		if len(paired) > 0 {
			checkStandSafety(t, ctx, db, policy, paired)
			if moderate {
				checkStandModerate(t, ctx, db, paired)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(totals)) {
			g := totals[name]
			mean := math.NaN()
			if len(rates[name]) > 0 {
				mean = 0
				for _, v := range rates[name] {
					mean += v
				}
				mean /= float64(len(rates[name]))
			}
			t.Logf("variant %s %s measured=%d caps=%d high=%d new=%d/%d lost=%d highLost=%d HR/HRV=%d/%d near=%d far=%d unpaired=%d lostSignals=%d mean=%.2f signals=%d both=%d retainedLost=%d", policy, name, g.Measured, g.Caps, g.High, g.NewModerate, g.NewHigh, g.LostCap, g.LostHigh, g.HRAdded, g.HRVAdded, g.SupportNear, g.SupportFar, g.SupportUnpaired, g.SupportLost, mean, g.SignalDays, g.ConfirmedBoth, g.RetainedLost)
		}
	}
}

func standChangeDevice(ns *NightSeries, dates []string) {
	for d, row := range ns.nights {
		if d < dates[len(dates)/2] {
			continue
		}
		v := *row
		if row.HR != nil {
			ch := *row.HR
			ch.Epoch = "stand-epoch"
			ch.Source = "stand-device"
			ch.Value += 3
			v.HR = &ch
		}
		if row.HRV != nil {
			ch := *row.HRV
			ch.Epoch = "stand-epoch"
			ch.Source = "stand-device"
			ch.Value *= 1.25
			v.HRV = &ch
		}
		ns.nights[d] = &v
	}
}

type standSignal struct {
	Metric   string `json:"metric"`
	Kind     string `json:"kind"`
	Category string `json:"category"`
	Strength string `json:"strength"`
}

type standNightResult struct {
	LiveLevel       string
	LiveHR, LiveHRV bool
	Signals         []standSignal
	Level           string
	HR, HRV         bool
}

type standMorningPair struct {
	Scenario               string
	DayID                  int
	RawLevel               string
	RawHR, RawHRV          bool
	StableLevel            string
	StableHR, StableHRV    bool
	Signals, StableSignals []standSignal
	LiveLevel              string
	LiveHR, LiveHRV        bool
}

func checkStandSafety(t *testing.T, ctx context.Context, db *DB, policy string, pairs []standMorningPair) {
	t.Helper()
	payload, err := json.Marshal(pairs)
	if err != nil {
		t.Fatal("stand safety encoding")
	}
	query := standPairSQL + `select * from (` + dbtmetrics.StandIllnessSafetySQL("pairs") + `) as report`
	rows, err := db.pool.Query(ctx, query, json.RawMessage(payload))
	if err != nil {
		t.Fatal("stand safety query")
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var mode, group string
		var n, caps, high, moderateAdded, highAdded, lost, addedFlags, lostFlags, flags, lowered, dropped, added, raised, rawFlags, contextOnly int
		if rows.Scan(&mode, &group, &n, &caps, &high, &moderateAdded, &highAdded, &lost, &addedFlags, &lostFlags, &flags, &lowered, &dropped, &added, &raised, &rawFlags, &contextOnly) != nil {
			t.Fatal("stand safety scan")
		}
		counts[mode] += n
		if lowered != 0 {
			t.Fatal("safety policy downgraded existing high")
		}
		t.Logf("safety %s %s %s days=%d caps=%d high=%d new=%d/%d lost=%d flags=+%d/-%d total=%d vsRaw=-%d/+%d raisedHigh=%d rawFlags=%d contextOnly=%d", policy, mode, group, n, caps, high, moderateAdded, highAdded, lost, addedFlags, lostFlags, flags, dropped, added, raised, rawFlags, contextOnly)
	}
	if rows.Err() != nil || counts["original"] != len(pairs) || counts["union"] != len(pairs) {
		t.Fatal("incomplete safety comparison")
	}
}

const standPairSQL = `with pairs as (
 select "Scenario" as scenario,"DayID" as day_id,"RawLevel" as raw_level,"RawHR" as raw_hr,"RawHRV" as raw_hrv,
 "StableLevel" as stable_level,"StableHR" as stable_hr,"StableHRV" as stable_hrv,"Signals" as signals,"StableSignals" as stable_signals,"LiveLevel" as live_level,"LiveHR" as live_hr,"LiveHRV" as live_hrv
 from jsonb_to_recordset($1::jsonb) x("Scenario" text,"DayID" int,"RawLevel" text,"RawHR" bool,"RawHRV" bool,"StableLevel" text,"StableHR" bool,"StableHRV" bool,"Signals" jsonb,"StableSignals" jsonb,"LiveLevel" text,"LiveHR" bool,"LiveHRV" bool))
 `

func checkStandModerate(t *testing.T, ctx context.Context, db *DB, pairs []standMorningPair) {
	t.Helper()
	payload, err := json.Marshal(pairs)
	if err != nil {
		t.Fatal("moderate encoding")
	}
	sql := standPairSQL + "select * from (" + dbtmetrics.StandIllnessModerateSQL("pairs") + ") report"
	rows, err := db.pool.Query(ctx, sql, json.RawMessage(payload))
	if err != nil {
		t.Fatalf("moderate comparison %T", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var mode, group string
		var n, dropped, supported, rescued, recovered, newMod, newHigh, flags, lowered, lost, load, persistent, hr, hrv, added, mismatch int
		if rows.Scan(&mode, &group, &n, &dropped, &supported, &rescued, &recovered, &newMod, &newHigh, &flags, &lowered, &lost, &load, &persistent, &hr, &hrv, &added, &mismatch) != nil {
			t.Fatal("moderate scan")
		}
		counts[mode] += n
		if mismatch != 0 {
			t.Errorf("live dbt diverged on %d mornings in %s", mismatch, group)
		}
		if lowered != 0 || recovered > supported || rescued > dropped {
			t.Fatal("invalid moderate safety comparison")
		}
		// Zero added channel flags is sufficient for both distance limits.
		if mode == "persistent-resp" && (newMod != 0 || newHigh != 0 || flags != 0 || (group == "full" && (dropped != rescued || added != 0))) {
			t.Errorf("persistent-resp failed restriction or channel checks in %s", group)
		}
		t.Logf("moderate %s %s missing=%d eligible=%d rescued=%d recovered=%d new=%d/%d flags=%d lost=%d load/persistent=%d/%d hr/hrv=%d/%d added=%d", mode, group, dropped, supported, rescued, recovered, newMod, newHigh, flags, lost, load, persistent, hr, hrv, added)
	}
	if rows.Err() != nil || len(counts) != 16 || counts["persistent-resp"] != len(pairs) {
		t.Fatal("incomplete moderate comparison")
	}
	for _, n := range counts {
		if n != len(pairs) {
			t.Fatal("invalid moderate row count")
		}
	}
}
