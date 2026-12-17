package storage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var errNoHistoricalMetrics = errors.New("no retained metrics for historical insight date")

// VerifyHistoricalDailyInsightReadAccess proves that an offline reviewer can
// read the two retained sources used by historical snapshot reconstruction.
// Without this probe, a connection pointed at a registry or otherwise
// unauthorized schema can degrade into a misleading all-unavailable corpus.
func (s *DB) VerifyHistoricalDailyInsightReadAccess(ctx context.Context) error {
	for _, table := range []string{"daily_scores", "metric_points"} {
		var probe int
		err := s.pool.QueryRow(ctx, fmt.Sprintf("SELECT 1 FROM %s LIMIT 1", table)).Scan(&probe)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("probe historical insight source %s: %w", table, err)
		}
	}
	return nil
}

// BuildHistoricalDailyInsightSnapshot reconstructs a candidate Today snapshot
// for offline B1 review. It reads only the bounded cache/derived state that is
// relevant to date and deliberately does not create a bundle, persist an
// EnergyBank snapshot, call a provider, or observe any tenant feature flag.
//
// It is not a client API and must remain outside serving paths. The resulting
// candidate reflects the retained aggregate state at materialization time;
// it is not a claim about what a browser rendered on the historical date.
func (s *DB) BuildHistoricalDailyInsightSnapshot(ctx context.Context, date, lang string) (*health.DailyInsightSnapshot, error) {
	return s.historicalSnapshot(ctx, date, lang, nil)
}

// The offline diary probe can attach date-bounded observations before the sleep claim.
func (s *DB) historicalSnapshot(ctx context.Context, date, lang string, enrich func(*health.DailyInsightSnapshot, *health.BriefingResponse)) (*health.DailyInsightSnapshot, error) {
	parsedDate, err := time.Parse("2006-01-02", date)
	if err != nil {
		return nil, fmt.Errorf("invalid historical insight date %q: %w", date, err)
	}

	// Reconstruct the selected day's raw-point sample counts as well as its
	// cached values. With the cache-only path HRV.SampleCount is always zero,
	// so every otherwise-complete historical recovery becomes data_accruing.
	// freshDayFromRaw is date-bounded and read-only for historical dates too.
	data := s.rawMetricsFromDailyScoresAt(date, true)
	if data == nil {
		data = s.rawMetricsFromPoints(date)
	}
	if data == nil {
		return nil, fmt.Errorf("%w %s", errNoHistoricalMetrics, date)
	}
	s.supplementWristTemp(data, date)
	s.populateHistoricalActivityContext(data, date)

	projection, err := s.morningReadinessProjection(ctx, data)
	if err != nil {
		return nil, err
	}
	resp, err := s.computeBriefingSQL(ctx, data, lang, &projection)
	if err != nil {
		return nil, err
	}
	if resp.Sleep != nil && data.ReadinessEvidence != nil {
		latest := data.ReadinessEvidence.SleepDuration
		if latest.Present && latest.Value != nil && latest.SourceDate == date {
			value := *latest.Value
			resp.Sleep.LatestTotal = &value
			resp.Sleep.LatestDate = latest.SourceDate
		}
	}
	if err := s.applyHistoricalEnergySnapshot(ctx, resp, date, lang); err != nil {
		return nil, err
	}
	health.EnrichLabels(resp, health.GetStrings(lang))
	resp.DailyDecision, err = s.dailyDecision(ctx, resp)
	if err != nil {
		return nil, err
	}

	s.attachReadinessExplanation(ctx, resp, data, "historical_insight")
	resp, night, err := s.insightSleepBriefing(ctx, resp)
	if err != nil {
		return nil, err
	}
	snapshot := health.BuildHistoricalDailyInsightSnapshot(resp, lang)
	applyRecordedSleepPresentation(snapshot, night, lang)
	if snapshot == nil {
		return nil, fmt.Errorf("build historical daily insight snapshot for %s", date)
	}

	s.addInsightExplanations(ctx, snapshot, resp, night, s.reportTZLocationContext(ctx))
	if enrich != nil {
		enrich(snapshot, resp)
	}
	// B0 is part of the frozen claim packet even when its tenant flag is off:
	// this is an offline candidate exercise, not an attempt to serve an
	// unapproved claim. A time after the finalization boundary makes the
	// historical evaluation deterministic for the requested local date.
	loc := s.reportTZLocation()
	finalizedAt := time.Date(parsedDate.Year(), parsedDate.Month(), parsedDate.Day(), 18, 1, 0, 0, loc)
	claim, err := s.EvaluateRecentSleepBelowReference(ctx, date, finalizedAt)
	if err != nil {
		// B1 corpus preparation is deliberately usable against retained
		// aggregate state before the optional B0 canonical-night contract has
		// been migrated. A missing B0 table means only that the sleep claim is
		// unavailable; it must not erase valid overall/recovery/energy review
		// candidates. Any other database failure remains visible to the caller.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return snapshot, nil
		}
		return nil, fmt.Errorf("evaluate historical recent sleep claim for %s: %w", date, err)
	}
	return health.ApplyRecentSleepBelowReference(snapshot, claim, lang), nil
}

func (s *DB) populateHistoricalActivityContext(data *health.RawMetrics, date string) {
	ctx, cancel := queryCtx()
	defer cancel()
	var steps, calories *float64
	if err := s.pool.QueryRow(ctx, `
		SELECT steps, calories
		FROM daily_scores
		WHERE date = $1`, date).Scan(&steps, &calories); err == nil {
		if steps != nil {
			data.StepsToday = *steps
		}
		if calories != nil {
			data.ActiveEnergyToday = *calories
		}
	}
}

func (s *DB) applyHistoricalEnergySnapshot(ctx context.Context, resp *health.BriefingResponse, date, lang string) error {
	if resp == nil || resp.EnergyBank == nil {
		return nil
	}
	snapshot, err := s.GetLatestEnergySnapshotForDate(ctx, date)
	if err != nil || snapshot == nil {
		// The bank frame has no numbers of its own: no snapshot, no bank.
		resp.EnergyBank = nil
		return nil
	}
	// Clamp, drain floor, capacity and band come from the energy_display_v1 macro.
	display, err := s.energySnapshotDisplay(snapshot)
	if err != nil {
		return err
	}
	resp.EnergyBank.Current = *display.Display
	resp.EnergyBank.Capacity = *display.Capacity
	resp.EnergyBank.DrainSoFar = *display.Drain
	if display.Band != nil {
		resp.EnergyBank.DisplayBand = *display.Band
	}
	// The verdict basis (morning capacity) comes from the same snapshot.
	resp.EnergyBank.MorningLevel = display.MorningLevel
	resp.EnergyBank.SnapshotComponents = snapshot.Components
	resp.EnergyBank.Components = nil
	resp.EnergyBank.Flags = snapshot.Flags
	// Strain and stress of that date come from its stored grid rows, as in
	// the live briefing.
	s.applyGridBankDay(ctx, resp.EnergyBank, date)

	return s.applySnapshotGuidanceLazy(ctx, resp, func() health.VerdictBands {
		bands, bandsErr := s.ComputeUserVerdictBandsThrough(ctx, date)
		if bandsErr != nil {
			return s.defaultVerdictBands()
		}
		return bands
	}, health.GetStrings(lang))
}
