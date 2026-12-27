package storage

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

type localReadinessCaptureKey struct{}

type LocalReadinessDecision struct {
	CapturedAt     time.Time                  `json:"captured_at"`
	Database       string                     `json:"database"`
	Role           string                     `json:"role"`
	Source         string                     `json:"source_schema"`
	FormulaVersion int                        `json:"formula_version"`
	Input          readinessScoreInput        `json:"input"`
	Candidates     json.RawMessage            `json:"hrv_candidates"`
	Reader         string                     `json:"reader"`
	Path           string                     `json:"reader_path"`
	Result         health.ReadinessProjection `json:"result"`
}

func (s *DB) CaptureLocalReadinessDecision(ctx context.Context, date, reader string) (LocalReadinessDecision, error) {
	packet := LocalReadinessDecision{FormulaVersion: ScoreVersion, Reader: reader}
	if s.profileGraphSchema == "" {
		return packet, errors.New("Readiness capture requires an isolated local profile graph")
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return packet, err
	}
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}, profileGraphSchema: s.profileGraphSchema}
		if err := tx.QueryRow(ctx, "select transaction_timestamp(),current_database(),current_user,current_schema()").Scan(&packet.CapturedAt, &packet.Database, &packet.Role, &packet.Source); err != nil {
			return err
		}
		ctx = context.WithValue(ctx, localReadinessCaptureKey{}, &packet)
		switch reader {
		case "history":
			packet.Path = "history"
			if _, err := unit.computeReadinessHistoryAt(ctx, 1, date); err != nil {
				return err
			}
		case "morning":
			packet.Path = "morning_warm"
			data := unit.rawMetricsFromDailyScoresAt(date, true)
			if data == nil {
				packet.Path = "morning_cold"
				data = unit.rawMetricsFromPoints(date)
			}
			if data == nil {
				return errors.New("no morning Readiness input")
			}
			if _, err := unit.morningReadinessProjection(ctx, data); err != nil {
				return err
			}
		default:
			return errors.New("unsupported Readiness reader")
		}
		if packet.Input.Date != date {
			return errors.New("no Readiness decision on the requested date")
		}
		// All input queries and the original product score share this snapshot.
		return tx.QueryRow(ctx, `select jsonb_agg(to_jsonb(c) order by observed_date desc) from (
            select days.d as observed_date,raw.ms as raw_ms,cache.hrv_avg::text::float8 as cached_ms,
                repair.key is not null as repair_pending, cache.hrv_avg is not null or cache.sleep_total is not null or cache.steps is not null as cache_row_eligible
            from (select ($1::date-n)::text as d from generate_series(0,30)n) days
            left join daily_scores cache on cache.date=days.d
            left join settings repair on repair.key=$2||days.d
            left join (select date as d, value as ms from (`+rawDayValuesSQL(localReadinessHRVPoints)+`) v) raw on raw.d=days.d) c`, date, hrvRepairKeyPrefix).Scan(&packet.Candidates)
	})
	return packet, err
}

// localReadinessHRVPoints are the HRV points of the captured window ending on $1.
const localReadinessHRVPoints = `SELECT metric_name, date, source, qty, quality FROM metric_points
	WHERE metric_name='heart_rate_variability' AND substring(date,1,10) BETWEEN ($1::date-30)::text AND $1::text`

// VerifyLocalReadinessDecision runs the installed HRV selection and complete
// score models from the same dated measurements seen by the product reader.
func (s *DB) VerifyLocalReadinessDecision(ctx context.Context, packet LocalReadinessDecision) error {
	if s.profileGraphSchema == "" || packet.FormulaVersion != ScoreVersion {
		return errors.New("unsupported local Readiness capture")
	}
	if packet.Reader != "history" && packet.Reader != "morning" {
		return errors.New("invalid captured reader")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadWrite})
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	var matches bool
	if err = tx.QueryRow(ctx, "select current_database()=$1 and current_user=$2 and current_schema()=$3", packet.Database, packet.Role, packet.Source).Scan(&matches); err != nil {
		return err
	}
	if !matches {
		return errors.New("Readiness capture belongs to another profile")
	}
	if packet.Input.NightMode {
		// Formula 5: the night series are recomputed from the profile's points and the captured
		// receipt is scored again by the worker's evaluation of the same macro text.
		return s.verifyNightLocalReadiness(ctx, packet)
	}
	id := rand.Text()
	_, err = tx.Exec(ctx, `insert into readiness_hrv_snapshot_inputs(snapshot_id,profile,target_date,reader,reader_path,snapshot_state,
             observed_date,raw_ms,cached_ms,repair_pending,cache_row_eligible,evidence_present)
        select $1,current_user,$2,$3,$4,'captured',observed_date,raw_ms,cached_ms,repair_pending,cache_row_eligible,$5
        from jsonb_to_recordset($6::jsonb)as c(observed_date text,raw_ms float8,cached_ms float8,repair_pending bool,cache_row_eligible bool)`,
		id, packet.Input.Date, packet.Reader, packet.Path, packet.Input.HRVPresent, packet.Candidates)
	if err != nil {
		return err
	}
	i := packet.Input
	// Formula 4 receipts carry the raw headline inputs; the replay derives the
	// headline key from them with the same macro the Go evaluation runs.
	inputJSON, err := json.Marshal(i)
	if err != nil {
		return err
	}
	var headline string
	if err := tx.QueryRow(ctx, `with raw_inputs as (select $1::text as case_id,h."HeadlineRHR" as h_rhr,h."HeadlineHRV" as h_hrv,
          h."HeadlineSleep" as h_sleep,h."HeadlineAwake" as h_awake
          from jsonb_to_record($2::jsonb) as h("HeadlineRHR" float8[],"HeadlineHRV" float8[],"HeadlineSleep" float8[],"HeadlineAwake" float8))
          select headline from (`+dbtmetrics.ReadinessHeadlineV4SQL("raw_inputs")+`) hl`, id, json.RawMessage(inputJSON)).Scan(&headline); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `insert into readiness_score_inputs(case_id,profile,target_date,reader,hrv_snapshot_id,rhr,sleep,
          rhr_present,sleep_present,low_sleep_quality,hrv_provisional,hrv_samples,headline,illness)
          values ($1,current_user,$2::date,$11,$1,$3,$4,$5,$6,$7,$8,$9,$12,$10)`,
		id, i.Date, i.RHR, i.Sleep, i.RHRPresent, i.SleepPresent, i.LowQuality, i.Provisional, i.Samples, i.Illness, packet.Reader, headline)
	if err != nil {
		return err
	}
	var selected []float64
	if err := tx.QueryRow(ctx, "select input_values from "+s.profileGraphRelation("semantic_readiness_hrv_component_v1")+" where profile=current_user and snapshot_id=$1", id).Scan(&selected); err != nil {
		return err
	}
	if !slices.Equal(selected, packet.Input.HRV) {
		return errors.New("dbt selected different dated HRV values than the product reader")
	}
	var got health.ReadinessProjection
	var band string
	err = tx.QueryRow(ctx, "select coalesce(raw_score,0),coalesce(display_score,0),coalesce(confidence,''),coalesce(cap_reason,''),coalesce(band,'') from "+s.profileGraphRelation("semantic_readiness_score_v1")+" where profile=current_user and case_id=$1", id).Scan(&got.RawScore, &got.DisplayScore, &got.Confidence, &got.CapReason, &band)
	if err != nil {
		return err
	}
	if got.RawScore != packet.Result.RawScore || got.DisplayScore != packet.Result.DisplayScore ||
		got.Confidence != packet.Result.Confidence || got.CapReason != packet.Result.CapReason || (packet.Reader == "history" && band != expectedBand(packet.Result)) {
		return errors.New("replayed Readiness differs from captured result")
	}
	return tx.Rollback(ctx)
}

// expectedBand is the band of a captured history result; a day without a score
// (formula 4) has none.
func expectedBand(p health.ReadinessProjection) string {
	if !p.HasScore() {
		return ""
	}
	return health.ReadinessBand(p.RawScore)
}

// verifyNightLocalReadiness replays a formula 5 capture. It recomputes the night series of the captured date
// from the profile graph's points and episodes and requires the receipt's series to be identical, then scores
// the receipt again with readiness_score_v8 (the macro of the worker model and the semantic reader) and
// requires the captured result.
func (s *DB) verifyNightLocalReadiness(ctx context.Context, packet LocalReadinessDecision) error {
	in := packet.Input
	nights, err := s.readinessNights(ctx, subtractDays(in.Date, readinessNightWindowDays-1), in.Date)
	if err != nil {
		return err
	}
	again := nightInputFor(readinessScoreInput{Date: in.Date}, nights)
	for _, c := range []struct {
		name      string
		got, want []health.NightValue
	}{{"NightHR", again.NightHR, in.NightHR}, {"NightHRV", again.NightHRV, in.NightHRV}} {
		got, _ := json.Marshal(c.got)
		want, _ := json.Marshal(c.want)
		if string(got) != string(want) {
			return errors.New("replayed " + c.name + " differs from the captured night series")
		}
	}
	if again.NightHRVQuality != in.NightHRVQuality {
		return errors.New("replayed night HRV quality differs from the captured one")
	}
	payload, err := json.Marshal([]readinessScoreInput{in})
	if err != nil {
		return err
	}
	var got health.ReadinessProjection
	var band *string
	err = s.pool.QueryRow(ctx, readinessScoresV8SQL+` select coalesce(raw_score,0),coalesce(display_score,0),coalesce(confidence,''),coalesce(cap_reason,''),band from scores`,
		json.RawMessage(payload), packet.Reader).Scan(&got.RawScore, &got.DisplayScore, &got.Confidence, &got.CapReason, &band)
	if err != nil {
		return err
	}
	bandText := ""
	if band != nil {
		bandText = *band
	}
	if got.RawScore != packet.Result.RawScore || got.DisplayScore != packet.Result.DisplayScore ||
		got.Confidence != packet.Result.Confidence || got.CapReason != packet.Result.CapReason ||
		(packet.Reader == "history" && bandText != expectedBand(packet.Result)) {
		return errors.New("replayed Readiness differs from captured result")
	}
	return nil
}
