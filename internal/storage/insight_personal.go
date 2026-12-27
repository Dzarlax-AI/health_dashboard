package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/ai"
	"health-receiver/internal/health"
)

func (s *DB) addPersonalContext(ctx context.Context, snap *health.DailyInsightSnapshot, b *health.BriefingResponse, lang string, now time.Time) {
	s.addPersonalWindow(ctx, snap, b, lang, now, 29)
}

func (s *DB) addPersonalWindow(ctx context.Context, snap *health.DailyInsightSnapshot, b *health.BriefingResponse, lang string, now time.Time, historyDays int) {
	epoch := s.briefingEpoch.Load()
	sessions, err := s.sessions(ctx, snap.Date, lang, now, 7, 14)
	workouts := map[string][]string{}
	if err == nil {
		for index, w := range sessions {
			// Use the same dbt comparison for the overview and the session
			// card. Do not mix sessions or change historical summaries.
			w.fact = w.overviewFact(snap.Date)
			if snap.WorkoutLink == nil && w.card.Date >= subtractDays(snap.Date, 2) {
				snap.WorkoutLink = &health.WorkoutLink{ID: w.card.ID, Date: w.card.Date, Label: w.when + " · " + w.card.Sport + " · " + w.card.Duration}
				if w.card.Date == snap.Date {
					snap.RecentWorkout = &w.fact
				}
			}
			if w.card.Date == snap.Date && snap.RecentWorkout != nil && index == 0 {
				workouts[w.card.Date] = append(workouts[w.card.Date], "recent_workout")
				continue
			}
			f := w.fact
			f.EditorSummary = strings.Replace(f.EditorSummary, "Completed today: ", "Тренировка — ", 1)
			f.ID = fmt.Sprintf("prior_workout_%d", index+1)
			f.Meaning = "completed session on " + w.card.Date
			if w.card.Date == snap.Date {
				f.ID = fmt.Sprintf("today_workout_%d", index+1)
			}
			workouts[w.card.Date] = append(workouts[w.card.Date], f.ID)
			f.EvidenceIDs = []string{f.ID}
			snap.PersonalFacts = append(snap.PersonalFacts, f)
		}
	}
	// Never rebuild missing historical caches on the Today read path.
	ctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	samples := map[string]*weekSample{}
	if raw := b.RawMetrics; raw != nil && raw.LastDate == snap.Date {
		for _, d := range raw.Daily {
			if d.Date >= subtractDays(snap.Date, 28) && d.Date < snap.Date {
				samples[d.Date] = &weekSample{Day: d.Date, Sleep: d.Sleep, Steps: d.Steps}
			}
		}
	}
	if b.ReadinessConfidence == health.ReadinessConfidenceFinal && (b.ReadinessServing == nil || b.ReadinessServing.Status == health.ReadinessServingFresh) {
		score := b.ReadinessDisplayScore
		if score == 0 {
			score = b.ReadinessToday
		}
		if pts, err := s.readinessFromCacheThrough(ctx, historyDays, snap.Date); err == nil && len(pts) > 0 && pts[len(pts)-1].Date >= subtractDays(snap.Date, 2) {
			addWeekRecovery(samples, snap.Date, score, pts)
			if _, offline := s.pool.(diaryPool); offline && samples[snap.Date] != nil && samples[snap.Date].Recovery != nil {
				for _, p := range pts {
					if p.Date >= subtractDays(snap.Date, 90) && p.Date < subtractDays(snap.Date, 28) && !p.NoScore && p.Score >= 0 && p.Score <= 100 {
						samples[p.Date] = &weekSample{Day: p.Date, Recovery: &p.Score}
					}
				}
			}
		}
	}
	if s.patterns.enabled.Load() && snap.Date == now.Format("2006-01-02") && b.Date == snap.Date {
		scores := map[string]int{}
		for date, sample := range samples {
			if date <= snap.Date && sample.Recovery != nil {
				scores[date] = *sample.Recovery
			}
		}
		raw, _ := json.Marshal(scores)
		seed := health.PatternSeed{Date: snap.Date, Zone: now.Location().String(), Scores: string(raw), Epoch: epoch, Hour: patternHour(now), Version: snap.PolicyDigest}
		if cmp := b.SleepDurationComparison; cmp != nil && cmp.Status == health.SleepComparisonAvailable && cmp.WakeDate == snap.Date && cmp.DurationMinutes != nil {
			seed.SleepMinutes = *cmp.DurationMinutes
			seed.Version += "|" + cmp.FactVersion
		}
		seed.Energy = -1
		if bank := b.EnergyBank; bank.SupportsCurrentEnergy(b.Date) && bank.Availability == "final" && bank.ValueDate == "" {
			seed.Energy = bank.Current
		}
		snap.PatternSeed = seed
	}
	if len(samples) > 0 || len(workouts) > 0 {
		snap.PersonalFacts = append(snap.PersonalFacts, s.weekFacts(ctx, snap.Date, samples, workouts)...)
	}
	if b.Date == snap.Date && now.Format("2006-01-02") == snap.Date && ctx.Err() == nil {
		snap.PersonalFacts = append(snap.PersonalFacts, s.todayObservations(ctx, now, b)...)
	}
	if bank := b.EnergyBank; bank.SupportsCurrentEnergy(b.Date) && bank.Availability == "final" && ctx.Err() == nil {
		var direction string
		var median float64
		var n int
		sql := dbtmetrics.InsightEnergyHourV2SQL("grid_hourly_composites")
		if s.pool.QueryRow(ctx, sql, now, now.Location().String(), bank.Current).Scan(&median, &n, &direction) == nil {
			gap := float64(bank.Current) - median
			snap.PersonalFacts = append(snap.PersonalFacts, health.DailyInsightNarrativeFact{StoryGap: &gap, ID: "energy_same_hour", EditorSummary: "Current energy is " + direction + " the personal median for this time of day.", EditorLinks: []string{"energy_authoritative_state"}, Domain: "energy", Authority: "derived", Fresh: true, Window: "same local hour over preceding 28 days", Statement: fmt.Sprintf("Energy now %d is %s the same-hour personal median %g over %d comparable days (hourly energy history). This is a score comparison only.", bank.Current, direction, median, n), EvidenceIDs: []string{"energy_authoritative_state"}})
		}
	}
}

// Only aligned aggregates from the briefing and the served score history.
type weekSample struct {
	Day      string   `json:"day"`
	Sleep    *float64 `json:"sleep,omitempty"`
	Steps    *float64 `json:"steps,omitempty"`
	Recovery *int     `json:"recovery,omitempty"`
}

func addWeekRecovery(samples map[string]*weekSample, date string, score int, pts []health.ReadinessPoint) {
	matched := false
	for _, p := range pts {
		if p.Date == date && !p.NoScore && p.Score == score {
			matched = true
		}
	}
	if !matched {
		return
	}
	for _, p := range pts {
		if p.Date > date || p.Date < subtractDays(date, 28) || p.NoScore || p.Score < 0 || p.Score > 100 {
			continue
		}
		if samples[p.Date] == nil {
			samples[p.Date] = &weekSample{Day: p.Date}
		}
		samples[p.Date].Recovery = &p.Score
	}
}

func (s *DB) weekFacts(ctx context.Context, date string, samples map[string]*weekSample, workouts map[string][]string) []health.DailyInsightNarrativeFact {
	observations := make([]weekSample, 0, len(samples))
	for _, sample := range samples {
		if sample.Day < subtractDays(date, 28) {
			continue
		}
		observations = append(observations, *sample)
	}
	raw, err := json.Marshal(observations)
	if err != nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, dbtmetrics.InsightWeekSQL(), date, string(raw))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var days []string
	var history []health.DailyInsightNarrativeFact
	var medians string
	var comparison *string
	for rows.Next() {
		var day string
		var delta *string
		var minutes, steps, score *int
		if rows.Scan(&day, &minutes, &steps, &score, &medians, &comparison, &delta) != nil {
			return nil
		}
		// Only typed dbt cells can authorize historical numbers. The date,
		// workout IDs and comparison signs are never numeric evidence.
		if day < date {
			var changes map[string]int
			if delta != nil && json.Unmarshal([]byte(*delta), &changes) != nil {
				return nil
			}
			for _, cell := range []struct {
				metric string
				value  *int
			}{
				{"morning_recovery", score}, {"sleep_min", minutes}, {"recorded_steps", steps},
			} {
				if cell.value != nil {
					f := historicalValue(day, cell.metric, fmt.Sprint(*cell.value), "weekly_history")
					if change, ok := changes[cell.metric]; ok && (change == -1 || change == 1) {
						phrases := map[string][2]string{
							"sleep_min":        {"Записано меньше сна, чем накануне. Полнота записи неизвестна.", "Записано больше сна, чем накануне. Полнота записи неизвестна."},
							"morning_recovery": {"Утренняя оценка восстановления снизилась по сравнению с предыдущим утром.", "Утренняя оценка восстановления выросла по сравнению с предыдущим утром."},
							"recorded_steps":   {"Шагов записано меньше, чем накануне.", "Шагов записано больше, чем накануне."},
						}
						f.EditorSummary = phrases[cell.metric][(change+1)/2]
						f.EditorLinks = []string{"history_" + cell.metric + "_" + subtractDays(day, 1)}
					}
					history = append(history, f)
				}
			}
		}
		fields := []string{day}
		if day == date {
			fields = append(fields, "today so far (see current facts)")
		}
		if minutes != nil {
			fields = append(fields, fmt.Sprintf("recorded sleep_min=%d (capture may be partial)", *minutes))
		}
		if steps != nil {
			fields = append(fields, fmt.Sprintf("recorded_steps=%d", *steps))
		}
		if score != nil {
			fields = append(fields, fmt.Sprintf("morning_recovery=%d", *score))
		}
		fields = append(fields, workouts[day]...)
		if len(fields) == 1 {
			fields = append(fields, "unknown")
		}
		days = append(days, strings.Join(fields, " "))
	}
	if rows.Err() != nil || len(days) != 7 {
		return nil
	}
	facts := []health.DailyInsightNarrativeFact{{ID: "weekly_history", Window: "seven local dates, oldest first", Fresh: true, Authority: "derived", Statement: strings.Join(days, "; "), EvidenceIDs: []string{"weekly_history"}}}
	if medians != "{}" {
		var values map[string]*float64
		if json.Unmarshal([]byte(medians), &values) == nil {
			for _, metric := range []string{"morning_recovery", "sleep_min", "recorded_steps"} {
				if v := values[metric]; v != nil {
					history = append(history, historicalValue("median", metric, fmt.Sprint(*v), "personal_reference"))
				}
			}
		}
		facts = append(facts, health.DailyInsightNarrativeFact{ID: "personal_reference", Window: "prior 28 calendar days excluding today", Authority: "derived", Fresh: true, Statement: "Personal medians for recorded days only (10+ per metric): " + medians, EvidenceIDs: []string{"personal_reference"}})
	}
	if comparison != nil && *comparison != "{}" {
		var narrative struct{ Story string }
		if json.Unmarshal([]byte(*comparison), &narrative) != nil {
			return facts
		}
		facts = append(facts, health.DailyInsightNarrativeFact{ID: "morning_comparison", EditorSummary: narrative.Story, EditorLinks: []string{"readiness_current", "weekly_history"}, Domain: "recovery", Window: "this morning", Authority: "derived", Fresh: true, Statement: "Confirmed morning score comparisons only (-1 lower, 0 equal, 1 higher). No inference about feelings or causes. " + *comparison, EvidenceIDs: []string{"readiness_current", "weekly_history"}})
	}
	return append(facts, history...)
}

func historicalValue(day, metric, value, parent string) health.DailyInsightNarrativeFact {
	window := day
	if day == "median" {
		window = "median over preceding 28 days excluding today"
	}
	return health.DailyInsightNarrativeFact{ID: "history_" + metric + "_" + day, Window: window, Authority: "derived", Fresh: true, Statement: metric + "=" + value, DisplayValues: []string{value}, EvidenceIDs: []string{parent}}
}

// Use a marked opening fragment for legacy cards without a short headline.
func insightTitle(text string) string {
	title, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if i := strings.IndexAny(title, ".!?"); i >= 0 {
		title = title[:i+1]
	}
	title = strings.TrimSpace(title)
	if strings.ContainsAny(title, "@<>/") || ai.RejectSensitiveMetrics([]byte(title)) != nil {
		return ""
	}
	words := strings.Fields(title)
	if len([]rune(title)) > 90 || len(words) > 12 {
		words = words[:min(len(words), 8)]
		for len(words) > 0 && len([]rune(strings.Join(words, " "))) > 80 {
			words = words[:len(words)-1]
		}
		if len(words) < 3 {
			return ""
		}
		return strings.TrimRight(strings.Join(words, " "), ",:;—-") + "…"
	}
	return title
}

// Keep fingerprints inside the accepted slot only. Historical values and
// identifiers never enter the writer packet or the public response.
func cardFingerprints(in health.AIInsightInput) map[string]string {
	if in.Slot != health.DailyInsightNarrativeOverallSlot {
		return nil
	}
	out := map[string]string{}
	for _, f := range in.Facts {
		if !f.Fresh || f.ID == "" || strings.HasPrefix(f.ID, "history_") || f.ID == "weekly_history" || f.ID == "personal_reference" || strings.HasPrefix(f.ID, "prior_workout_") {
			continue
		}
		b, _ := json.Marshal([]any{f.Statement, f.DisplayValues})
		out[f.ID] = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	return out
}

func (s *DB) AddRecentInsightTopics(ctx context.Context, in *health.AIInsightInput) {
	if in.Slot != health.DailyInsightNarrativeOverallSlot {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	rows, err := s.pool.Query(ctx, `select date,coalesce(narrative->'fact_fingerprints','{}'::jsonb),narrative->'insight'->'fact_ids',coalesce(narrative->'insight'->>'text','') from daily_insight_narrative_slots
 where date between $1 and $2 and lang=$3 and slot='overall' and narrative_input_hash is not null and narrative is not null order by date desc`, subtractDays(in.Date, 6), in.Date, in.Locale)
	if err != nil {
		return
	}
	defer rows.Close()
	var previous *health.PreviousCard
	var topics [][]string
	var titles []string
	for rows.Next() {
		var raw []byte
		var ids []string
		var prose, day string
		var hashes []byte
		if rows.Scan(&day, &hashes, &raw, &prose) != nil || strings.TrimSpace(prose) == "" || json.Unmarshal(raw, &ids) != nil {
			continue
		}
		if title := insightTitle(prose); title != "" && !slices.Contains(titles, title) {
			titles = append(titles, title)
		}
		var known []string
		for _, f := range in.Facts {
			if slices.Contains(ids, f.ID) {
				known = append(known, f.ID)
			}
		}
		if previous == nil {
			previous = &health.PreviousCard{Date: day, Headline: insightTitle(prose), Mentioned: known}
			var old map[string]string
			if day == in.Date && json.Unmarshal(hashes, &old) == nil && len(old) > 0 {
				for id, v := range cardFingerprints(*in) {
					if old[id] != v {
						previous.Updated = append(previous.Updated, id)
					}
				}
				slices.Sort(previous.Updated)
			}
		}
		if len(known) > 0 {
			topics = append(topics, known)
		}
	}
	if rows.Err() == nil {
		in.PreviousCard = previous
		in.RecentTopics = topics
		in.PreviousHeadlines = titles
	}
}

// todayActivityDate is the local date of the facts ($1 cutoff, $2 zone of
// InsightTodayV2SQL).
const todayActivityDate = `to_char($1::timestamptz at time zone $2::text,'YYYY-MM-DD')`

// todayActivitySource is the hourly active energy of the AI facts: the grid's
// measured hours of the date (the day's one source), or hourly_metrics while the
// grid has no hour of it.
const todayActivitySource = `(select 'active_energy' as metric_name, g.date||' '||lpad(g.local_hour::text,2,'0') as hour,
	g.kcal_source as source, g.active_kcal as avg_val from grid_hourly_measured g
	where g.date=` + todayActivityDate + ` and g.active_kcal is not null
	union all select h.metric_name, h.hour, h.source, h.avg_val from hourly_metrics h
	where h.metric_name='active_energy' and substring(h.hour,1,10)=` + todayActivityDate + `
	and not exists (select 1 from grid_hourly_measured m where m.date=` + todayActivityDate + `)) today_activity`

// todayObservations states today so far. Load and daytime stress come from
// the unified grid day as the server assembled it (health.DaySignals, the
// same values as the briefing and the Energy screen), never re-derived here.
func (s *DB) todayObservations(ctx context.Context, now time.Time, b *health.BriefingResponse) []health.DailyInsightNarrativeFact {
	var current, morning *int
	if bank := b.EnergyBank; bank.SupportsCurrentEnergy(b.Date) && bank.Availability == "final" && bank.ValueDate == "" {
		current = &bank.Current
		morning = bank.MorningLevel
	}
	var activity, nap float64
	if raw := b.RawMetrics; raw != nil && raw.LastDate == b.Date {
		activity, nap = raw.ActiveEnergyToday, raw.NapToday
	}
	sig := s.insightDaySignals(ctx, b)
	var sigDate, state *string
	var elevated *bool
	if sig != nil {
		sigDate, state, elevated = &sig.Date, &sig.StressState, &sig.StressElevated
	} else {
		sig = &health.DaySignals{}
	}
	sql := dbtmetrics.InsightTodayV2SQL(s.productArchiveRelation(ctx, "energy_snapshots", "tenant_native_energy_snapshot_v1"), todayActivitySource)
	rows, err := s.pool.Query(ctx, sql, now, now.Location().String(), current, morning, activity, nap,
		sigDate, sig.AsOfHour, sig.LoadPct, sig.LoadF4, sig.DayStress, sig.RestHours, state, elevated)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var facts []health.DailyInsightNarrativeFact
	for rows.Next() {
		var id, statement string
		if rows.Scan(&id, &statement) != nil {
			return nil
		}
		domain := "activity"
		switch id {
		case "today_rest":
			domain = "sleep"
		case "today_energy_change", "today_energy_path":
			domain = "energy"
		case "stress_coverage":
			domain = "stress"
		case "today_stress":
			statement += ". Physiological signal only. No inference about emotions, exercise, rest or causes."
		}
		facts = append(facts, health.DailyInsightNarrativeFact{ID: id, EditorSummary: statement, Domain: domain, Window: "today so far, observed intervals only", Authority: "derived", Fresh: true, Statement: statement, EvidenceIDs: []string{id}})
	}
	if rows.Err() != nil {
		return nil
	}
	return facts
}

func (w session) overviewFact(day string) health.DailyInsightNarrativeFact {
	fact := w.fact
	if w.card.Date == day && w.comparison != "" {
		fact.Statement = strings.TrimSuffix(fact.Statement, ".") + w.comparison
	}
	return fact
}

// insightDaySignals is the grid day of the briefing when it is the briefing's
// own date; otherwise (a replay or a briefing built without it) the same
// assembler is read for that date. nil when the grid has nothing for the date.
func (s *DB) insightDaySignals(ctx context.Context, b *health.BriefingResponse) *health.DaySignals {
	if b.DaySignals != nil && b.DaySignals.Date == b.Date {
		return b.DaySignals
	}
	days, err := s.GridDaySignals(ctx, b.Date, b.Date)
	if err != nil || len(days) == 0 {
		return nil
	}
	return &days[0]
}
