package storage

import (
	"context"
	"encoding/json"
	"fmt"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
	"health-receiver/internal/health"
)

// TodayGuidanceInput mirrors the arguments of the Go resolver it replaced (kept as a test oracle).
// A nil pointer is the same "absent" state as in Go.
type TodayGuidanceInput struct {
	Energy    *health.EnergyBank
	Readiness *health.ReadinessServingState
	Illness   *health.IllnessSuspicion
	Sleep     *health.SleepQualityBreakdown
}

// TodayGuidanceDecision is the macro's explained result for one input.
type TodayGuidanceDecision struct {
	Guidance        *health.DashboardTodayGuidance
	BaseAction      string
	IllnessCap      string
	ReadinessCapped bool
	SleepCapped     bool
	ReasonLocked    bool
	ReasonCode      string
	CapKey          string // readiness cap rule named by ReasonCode readiness_capped
}

var todayGuidanceSQL = `with inputs as (
	select i.ord::text as case_id, nullif(i.energy_action,'') as energy_action,
	       i.readiness_status, i.readiness_confidence, i.readiness_reason, i.illness_confidence, i.sleep_confidence
	from jsonb_to_recordset($1::jsonb) as i(ord int, energy_action text, readiness_status text,
		readiness_confidence text, readiness_reason text, illness_confidence text, sleep_confidence text)
), decision as (` + dbtmetrics.TodayGuidanceSQL("inputs") + `)
select case_id::int, action, confidence, reason_code, base_action, coalesce(illness_cap,''), coalesce(cap_key,''),
       readiness_capped, sleep_capped, reason_locked
from decision order by case_id::int`

// ResolveTodayGuidance evaluates the dbt today_guidance_v1 macro for each input
// and localises the result. Only the decision logic runs in SQL; labels and
// reasons come from ls exactly as in the Go resolver it replaced (kept as a test oracle).
// Entries without an Energy verdict are nil, like the Go resolver.
func (s *DB) ResolveTodayGuidance(ctx context.Context, ls health.LangStrings, inputs ...TodayGuidanceInput) ([]*TodayGuidanceDecision, error) {
	type row struct {
		Ord                 int     `json:"ord"`
		EnergyAction        string  `json:"energy_action"`
		ReadinessStatus     *string `json:"readiness_status"`
		ReadinessConfidence *string `json:"readiness_confidence"`
		ReadinessReason     *string `json:"readiness_reason"`
		IllnessConfidence   *string `json:"illness_confidence"`
		SleepConfidence     *string `json:"sleep_confidence"`
	}
	rows := make([]row, len(inputs))
	for i, in := range inputs {
		r := row{Ord: i}
		if in.Energy != nil && in.Energy.ActionVerdict != health.InsufficientData {
			r.EnergyAction = in.Energy.ActionVerdict
		}
		if in.Readiness != nil {
			r.ReadinessStatus, r.ReadinessConfidence = &in.Readiness.Status, &in.Readiness.Confidence
			r.ReadinessReason = &in.Readiness.Reason
		}
		if in.Illness != nil {
			r.IllnessConfidence = &in.Illness.Confidence
		}
		if in.Sleep != nil {
			r.SleepConfidence = &in.Sleep.Confidence
		}
		rows[i] = r
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	res, err := s.pool.Query(ctx, todayGuidanceSQL, json.RawMessage(payload))
	if err != nil {
		return nil, fmt.Errorf("today guidance: %w", err)
	}
	defer res.Close()
	out := make([]*TodayGuidanceDecision, len(inputs))
	for res.Next() {
		var ord int
		var action, confidence, code string
		d := &TodayGuidanceDecision{}
		if err := res.Scan(&ord, &action, &confidence, &code, &d.BaseAction, &d.IllnessCap, &d.CapKey, &d.ReadinessCapped, &d.SleepCapped, &d.ReasonLocked); err != nil {
			return nil, err
		}
		d.ReasonCode = code
		energyReason := ""
		if inputs[ord].Energy != nil {
			energyReason = inputs[ord].Energy.VerdictReason
		}
		d.Guidance = health.PresentDashboardTodayGuidance(action, confidence, code, d.CapKey, energyReason, ls)
		out[ord] = d
	}
	return out, res.Err()
}

// DecisionBoundary is the dbt daily_decision_boundary result for one set of
// receipt inputs (nil guidance/bank mean absent).
type DecisionBoundary struct{ Mode, Domain string }

var decisionBoundarySQL = `with decision_inputs as (
	select i.ord::text as profile, ''::text as capture, i.readiness, i.guidance_action, i.bank_action, i.illness, i.sleep
	from jsonb_to_recordset($1::jsonb) as i(ord int, readiness int, guidance_action text, bank_action text, illness text, sleep text)
), evaluated as (` + dbtmetrics.DailyDecisionSQL + `)
select profile::int, decision_mode, decision_domain from evaluated order by profile::int`

// DecisionBoundaries evaluates the existing daily_decision_boundary macro
// (fallback thresholds 80/50 and evidence domain) for the given rows.
func (s *DB) DecisionBoundaries(ctx context.Context, rows []DecisionBoundaryInput) ([]DecisionBoundary, error) {
	payload, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	res, err := s.pool.Query(ctx, decisionBoundarySQL, json.RawMessage(payload))
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []DecisionBoundary
	for res.Next() {
		var ord int
		var b DecisionBoundary
		if err := res.Scan(&ord, &b.Mode, &b.Domain); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, res.Err()
}

// DecisionBoundaryInput mirrors the decision_inputs relation.
type DecisionBoundaryInput struct {
	Ord            int     `json:"ord"`
	Readiness      int     `json:"readiness"`
	GuidanceAction *string `json:"guidance_action"`
	BankAction     *string `json:"bank_action"`
	Illness        *string `json:"illness"`
	Sleep          *string `json:"sleep"`
}

// Resolve the dated value before choosing today's action. A missing night can
// also suppress the legacy bank, leaving only the snapshot flags available.
func (s *DB) resolveBriefingGuidance(ctx context.Context, b *health.BriefingResponse, heldFlags []string, lang string, ls health.LangStrings) error {
	if len(heldFlags) > 0 {
		if b.EnergyBank == nil {
			b.EnergyBank = &health.EnergyBank{HRVZAbsent: true}
		}
		b.EnergyBank.Flags = heldFlags
		// The route allows default bands. ScreenBriefing repeats the strict lookup.
		if err := s.ApplyHeldEnergyValue(ctx, b, lang); err != nil {
			return err
		}
		b.EnergyBankCurrent = nil
	}
	b.EnergyBank.ExpireHeldVerdict(b.Date, ls)
	// Capture a fresh readiness basis before illness changes its serving
	// status to capped. For a current bank the cap updates the same pointer.
	basis := b.GuidanceBasis(ls)
	health.ApplyIllnessSafetyCap(b, ls)
	b.TodayGuidance = nil
	if basis == nil {
		if b.EnergyBank != nil {
			b.TodayGuidance = health.PresentDashboardTodayGuidance(health.InsufficientData, "low", health.GuidanceReasonEnergy, "", b.EnergyBank.VerdictReason, ls)
		}
	} else {
		guidance, err := s.ResolveTodayGuidance(ctx, ls, TodayGuidanceInput{Energy: basis, Readiness: b.ReadinessServing, Illness: b.IllnessSuspicion, Sleep: b.SleepQuality})
		if err != nil {
			return err
		}
		if guidance[0] != nil {
			b.TodayGuidance = guidance[0].Guidance
			if basis == b.EnergyBank && basis.ValueDate != "" && basis.ValueDate != b.Date && b.TodayGuidance != nil {
				b.TodayGuidance.Confidence = "low"
			}
		}
	}
	if len(heldFlags) > 0 && b.EnergyBank.ValueDate == "" {
		b.EnergyBank = nil
	}
	return nil
}
