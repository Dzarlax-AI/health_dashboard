package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"health-receiver/internal/health"

	"github.com/jackc/pgx/v5"
)

// storedMorning is the morning of one date as the grid pass stored it (stage
// 6a): the readiness projection and its night input (grid_daily_readiness),
// the illness signal (grid_daily_illness) and the Energy night HRV z
// (grid_daily_composites). The briefing reads it instead of recomputing the
// night vitals and the illness evidence from raw points.
type storedMorning struct {
	date       string
	projection health.ReadinessProjection
	input      readinessScoreInput
	latestHR   *health.LatestNight
	latestHRV  *health.LatestNight
	illness    *health.IllnessSuspicion
	energyHRVZ *float64
}

type storedMorningKey struct{}

// withStoredMorning makes attachNightVitals use the stored night of m.date.
func withStoredMorning(ctx context.Context, m *storedMorning) context.Context {
	return context.WithValue(ctx, storedMorningKey{}, m)
}

func storedMorningFrom(ctx context.Context, date string) *storedMorning {
	m, _ := ctx.Value(storedMorningKey{}).(*storedMorning)
	if m == nil || m.date != date {
		return nil
	}
	return m
}

// readStoredMorning reads the stored morning of date in one query. It returns
// nil when the pass has not written a readiness row for the date yet (the
// readiness and illness rows of a date are written together); the caller then
// takes the computing path.
func (s *DB) readStoredMorning(ctx context.Context, date string) (*storedMorning, error) {
	var (
		raw, display        *int16
		status, conf, capR  *string
		weight              *float64
		components          []string
		receipt             []byte
		latestHR, latestHRV []byte
		suspicion           []byte
		hrvZ                *float64
	)
	err := s.pool.QueryRow(ctx, `select r.raw_score, r.display_score, r.status, r.confidence, r.cap_reason,
		r.present_weight, r.components, r.receipt, r.latest_night_hr, r.latest_night_hrv,
		i.suspicion, c.night_hrv_z::float8
		from grid_daily_readiness r
		left join grid_daily_illness i on i.date = r.date
		left join grid_daily_composites c on c.date = r.date
		where r.date = $1`, date).
		Scan(&raw, &display, &status, &conf, &capR, &weight, &components, &receipt, &latestHR, &latestHRV, &suspicion, &hrvZ)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("stored morning %s: %w", date, err)
	}
	m := &storedMorning{date: date, energyHRVZ: hrvZ}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	m.projection = health.ReadinessProjection{Status: str(status), Confidence: str(conf), CapReason: str(capR), ComponentsPresent: components}
	if raw != nil && display != nil {
		m.projection.RawScore, m.projection.DisplayScore = int(*raw), int(*display)
	}
	if weight != nil {
		m.projection.PresentWeight = *weight
	}
	if len(components) == 0 {
		m.projection.ComponentsPresent = nil
	}
	if err := json.Unmarshal(receipt, &m.input); err != nil {
		return nil, fmt.Errorf("stored morning %s receipt: %w", date, err)
	}
	for _, l := range []struct {
		raw []byte
		dst **health.LatestNight
	}{{latestHR, &m.latestHR}, {latestHRV, &m.latestHRV}} {
		if len(l.raw) == 0 {
			continue
		}
		var n health.LatestNight
		if err := json.Unmarshal(l.raw, &n); err != nil {
			return nil, fmt.Errorf("stored morning %s latest night: %w", date, err)
		}
		*l.dst = &n
	}
	if len(suspicion) > 0 {
		var ill health.IllnessSuspicion
		if err := json.Unmarshal(suspicion, &ill); err != nil {
			return nil, fmt.Errorf("stored morning %s illness: %w", date, err)
		}
		m.illness = &ill
	}
	return m, nil
}

// applyStoredNight sets the night-window inputs of data from the stored row,
// as attachNightVitals would from the nights.
func (m *storedMorning) applyStoredNight(data *health.RawMetrics) {
	data.NightWindow = true
	data.NightHR, data.NightHRV, data.NightHRVQuality = m.input.NightHR, m.input.NightHRV, m.input.NightHRVQuality
	data.LatestNightHR, data.LatestNightHRV = m.latestHR, m.latestHRV
	data.EnergyNight = &health.EnergyNightVitals{HRVZ: m.energyHRVZ}
	if m.input.HeadlineSleep != nil && m.input.SleepSource != "" {
		data.DeviceSleep = &health.DeviceSleepSeries{Source: m.input.SleepSource, Nights: m.input.HeadlineSleep}
	} else if !m.input.SleepPresent && m.input.HeadlineSleep == nil {
		data.DeviceSleep = &health.DeviceSleepSeries{} // the stored score saw no sleep; the day totals must not add one
	}
}
