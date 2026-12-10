package health

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"

	"github.com/invopop/jsonschema"
)

// SourceGenerationPattern is the OpenAPI pattern of ReadinessExplanation.SourceGeneration:
// a decimal uint64 without leading zeros. It cannot live in a struct tag because
// the jsonschema tag parser splits on commas and would truncate "{0,19}".
const SourceGenerationPattern = `^(0|[1-9][0-9]{0,19})$`

var sourceGenerationRE = regexp.MustCompile(SourceGenerationPattern)

// ReadinessExplanation is the transport form of one readiness decision with
// enough detail for a client to reconstruct the displayed score (see
// VerifyReadinessExplanation). All fields are additive and the object is optional
// on BriefingResponse.
type ReadinessExplanation struct {
	Status         string `json:"status" jsonschema:"enum=calculated,enum=neutral_no_components,enum=no_components,enum=insufficient_components"`
	Date           string `json:"date"`
	Reader         string `json:"reader" jsonschema:"enum=morning,enum=history"`
	AsOf           string `json:"as_of"`
	FormulaVersion int    `json:"formula_version"`
	// SourceGeneration is the journal generation captured together with THIS
	// decision by its producer, as a decimal uint64 string. Absent until the
	// producer records it. Never derived from hdbt_state.
	SourceGeneration *string                `json:"source_generation,omitempty"`
	InputHash        string                 `json:"input_hash"`
	Inputs           []ExplanationInput     `json:"inputs"`
	Baselines        []ExplanationBaseline  `json:"baselines"`
	Components       []ExplanationComponent `json:"components"`
	Steps            ExplanationSteps       `json:"steps"`
	// RawScore, Displayed and Band are meaningful only when Status is calculated
	// (or neutral_no_components): for no_components / insufficient_components
	// (formula 4) there is no score, the integers are 0 and Band is absent.
	RawScore  int    `json:"raw_score"`
	Displayed int    `json:"displayed"`
	Band      string `json:"band,omitempty" jsonschema:"enum=optimal,enum=fair,enum=low"`
	// ComponentsPresent and PresentWeight describe the components that produced a z
	// (formula 4). A score needs at least two of hrv, rhr and sleep.
	ComponentsPresent   []string               `json:"components_present,omitempty"`
	PresentWeight       *float64               `json:"present_weight,omitempty"`
	Confidence          string                 `json:"confidence,omitempty" jsonschema:"enum=final,enum=provisional,enum=low"`
	CapReason           string                 `json:"cap_reason,omitempty"`
	PreviousDay         *ExplanationComparison `json:"previous_day" jsonschema:"nullable"`
	Baseline            *ExplanationComparison `json:"baseline" jsonschema:"nullable"`
	MoversVsPreviousDay []ExplanationMover     `json:"movers_vs_previous_day"`
	MoversVsBaseline    []ExplanationMover     `json:"movers_vs_baseline"`
	// TopMoversVs* are the movers to show, chosen by the server (readiness_top_movers_v1):
	// the three largest by |delta| and a residual of at least 0.5 points. Optional;
	// they are a subset of MoversVs* and are not part of the reconstruction.
	TopMoversVsPreviousDay []ExplanationMover      `json:"top_movers_vs_previous_day,omitempty"`
	TopMoversVsBaseline    []ExplanationMover      `json:"top_movers_vs_baseline,omitempty"`
	Limitations            []ExplanationLimitation `json:"limitations"`
	// Formula 5 (night window), all optional and outside the reconstruction. ComponentsUsed of
	// ComponentsTotal components made the score; ComponentsBasis is "full" (3 of 3) or "partial"
	// (2 of 3: a renormalised score, never a penalty). BaselineWarming names the night channels
	// (hrv, rhr) whose night value exists but whose baseline still needs nights. LatestNightHR and
	// LatestNightHRV are the newest eligible nights as of Date, for display only.
	ComponentsUsed  *int              `json:"components_used,omitempty"`
	ComponentsTotal *int              `json:"components_total,omitempty"`
	ComponentsBasis string            `json:"components_basis,omitempty" jsonschema:"enum=full,enum=partial"`
	BaselineWarming []string          `json:"baseline_warming,omitempty"`
	LatestNightHR   *LatestNightValue `json:"latest_night_hr,omitempty"`
	LatestNightHRV  *LatestNightValue `json:"latest_night_hrv,omitempty"`
}

type ExplanationInput struct {
	Key     string   `json:"key"`
	Value   *float64 `json:"value" jsonschema:"nullable"`
	Unit    string   `json:"unit"`
	Source  string   `json:"source,omitempty"`
	Window  string   `json:"window"`
	Quality string   `json:"quality,omitempty"`
	N       int      `json:"n"`
	// Formula 5 night inputs: the wake date of the night and the hours of the night window with points.
	NightDate string   `json:"night_date,omitempty"`
	CoverageH *float64 `json:"coverage_h,omitempty"`
}

type ExplanationBaseline struct {
	Key    string   `json:"key"` // hrv | rhr | sleep
	Center *float64 `json:"center" jsonschema:"nullable"`
	Spread *float64 `json:"spread" jsonschema:"nullable"`
	N      int      `json:"n"`
	Window string   `json:"window"`
	State  string   `json:"state" jsonschema:"enum=valid,enum=insufficient_observations,enum=zero_spread"`
}

type ExplanationZTerm struct {
	Key         string  `json:"key"` // today_vs_baseline | recent7_vs_baseline | clip_adjustment | duration_penalty | variability_penalty
	Z           float64 `json:"z"`
	Coefficient float64 `json:"coefficient"`
}

type ExplanationComponent struct {
	Key             string             `json:"key"` // hrv | rhr | sleep
	Z               float64            `json:"z"`
	ZTerms          []ExplanationZTerm `json:"z_terms"`
	WeightNominal   float64            `json:"weight_nominal"`
	WeightEffective float64            `json:"weight_effective"`
	Contribution    float64            `json:"contribution"`
	Points          float64            `json:"points"`
	// ZRaw and ZClipped are the sleep z part before and after the clamp to
	// [-2.5, +1.0] (formula 4); the duration and variability penalties are added
	// after it. Present only on the sleep component.
	ZRaw     *float64 `json:"z_raw,omitempty"`
	ZClipped *float64 `json:"z_clipped,omitempty"`
}

type ExplanationCap struct {
	Stage  string `json:"stage" jsonschema:"enum=evidence,enum=sleep_quality,enum=ceiling"`
	Reason string `json:"reason"`
	Limit  *int   `json:"limit,omitempty"` // ceiling only: 45 or 65
	Before int    `json:"before"`
	After  int    `json:"after"`
}

type ExplanationSteps struct {
	Intercept   float64          `json:"intercept"`
	Scale       float64          `json:"scale"`
	Numerator   float64          `json:"numerator"`
	Denominator float64          `json:"denominator"`
	PreClip     float64          `json:"pre_clip"`
	Clip        [2]float64       `json:"clip"`
	Clipped     float64          `json:"clipped"`
	Rounded     int              `json:"rounded"`
	Caps        []ExplanationCap `json:"caps"`
}

type ExplanationComparison struct {
	Date          string                 `json:"date,omitempty"`
	WindowFrom    string                 `json:"window_from,omitempty"`
	WindowThrough string                 `json:"window_through,omitempty"`
	N             int                    `json:"n,omitempty"`
	Displayed     int                    `json:"displayed"`
	Components    []ExplanationPoints    `json:"components"`
	Caps          []ExplanationCapEffect `json:"caps"`
}

type ExplanationPoints struct {
	Key    string  `json:"key"`
	Points float64 `json:"points"`
	N      int     `json:"n,omitempty"`
}

type ExplanationCapEffect struct {
	Reason string  `json:"reason"`
	Effect float64 `json:"effect"`
	N      int     `json:"n,omitempty"`
}

type ExplanationMover struct {
	Kind        string  `json:"kind" jsonschema:"enum=component,enum=cap,enum=residual"`
	Key         string  `json:"key"`
	DeltaPoints float64 `json:"delta_points"`
	Note        string  `json:"note,omitempty" jsonschema:"enum=absent_today,enum=absent_before"`
}

type ExplanationLimitation struct {
	Code      string `json:"code" jsonschema:"enum=previous_day_unavailable,enum=baseline_unavailable,enum=component_unavailable"`
	Component string `json:"component,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

const (
	ExplanationStatusCalculated = "calculated"
	ExplanationStatusNeutral    = "neutral_no_components"
	// Formula 4: too few components for a score.
	ExplanationStatusNoComponents           = "no_components"
	ExplanationStatusInsufficientComponents = "insufficient_components"

	ExplanationCapStageEvidence     = "evidence"
	ExplanationCapStageSleepQuality = "sleep_quality"
	ExplanationCapStageCeiling      = "ceiling"

	ExplanationMoverComponent = "component"
	ExplanationMoverCap       = "cap"
	ExplanationMoverResidual  = "residual"
	// ExplanationResidualKey is the key of the trailing residual mover.
	ExplanationResidualKey = "rounding_and_nonlinearity"

	ExplanationNoteAbsentToday  = "absent_today"
	ExplanationNoteAbsentBefore = "absent_before"

	// explanationTolerance is the float comparison tolerance of the client
	// reconstruction contract; integers compare exactly.
	explanationTolerance = 1e-9
)

// JSONSchemaExtend sets the full source_generation pattern, which cannot be
// expressed in a struct tag (invopop/jsonschema splits tags on commas).
func (ReadinessExplanation) JSONSchemaExtend(s *jsonschema.Schema) {
	if s == nil || s.Properties == nil {
		return
	}
	if prop, ok := s.Properties.Get("source_generation"); ok && prop != nil {
		prop.Pattern = SourceGenerationPattern
	}
}

// FormatSourceGeneration renders a captured journal generation for the wire.
func FormatSourceGeneration(generation uint64) string {
	return strconv.FormatUint(generation, 10)
}

// SourceGenerationFromDecision converts the generation stored with a decision
// (nil when the producer did not record one) to the wire form.
func SourceGenerationFromDecision(generation *uint64) *string {
	if generation == nil {
		return nil
	}
	formatted := FormatSourceGeneration(*generation)
	return &formatted
}

// ParseSourceGeneration accepts only canonical decimal uint64 strings.
func ParseSourceGeneration(value string) (uint64, error) {
	if !sourceGenerationRE.MatchString(value) {
		return 0, fmt.Errorf("source_generation %q is not a canonical decimal uint64", value)
	}
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("source_generation %q does not fit uint64: %w", value, err)
	}
	return parsed, nil
}

// UnmarshalJSON rejects a non-canonical or overflowing source_generation.
func (e *ReadinessExplanation) UnmarshalJSON(data []byte) error {
	type plain ReadinessExplanation
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.SourceGeneration != nil {
		if _, err := ParseSourceGeneration(*decoded.SourceGeneration); err != nil {
			return err
		}
	}
	*e = ReadinessExplanation(decoded)
	return nil
}

// ExplanationCapEffects sums (after - before) per cap reason.
func ExplanationCapEffects(caps []ExplanationCap) map[string]float64 {
	effects := map[string]float64{}
	for _, cap := range caps {
		effects[cap.Reason] += float64(cap.After - cap.Before)
	}
	return effects
}

// ExplanationCapRule is the readiness_score_v1.sql cap rule per stage.
func ExplanationCapRule(stage string, before int, limit *int) (int, error) {
	switch stage {
	case ExplanationCapStageEvidence:
		return min(before, 65), nil
	case ExplanationCapStageSleepQuality:
		return min(65, max(0, before-10)), nil
	case ExplanationCapStageCeiling:
		if limit == nil {
			return 0, fmt.Errorf("ceiling cap has no limit")
		}
		return min(*limit, before), nil
	}
	return 0, fmt.Errorf("unknown cap stage %q", stage)
}

func explanationClose(a, b float64) bool { return math.Abs(a-b) <= explanationTolerance }

// VerifyReadinessExplanation is the reference implementation of the client
// reconstruction algorithm: it recomputes the score from the payload and
// checks every comparison delta independently, then the residual last.
func VerifyReadinessExplanation(e ReadinessExplanation) error {
	s := e.Steps
	var pre float64
	switch e.Status {
	case ExplanationStatusNoComponents, ExplanationStatusInsufficientComponents:
		// No score: nothing to reconstruct. A score, a band or a cap would be a defect.
		if len(s.Caps) != 0 || e.Displayed != 0 || e.RawScore != 0 || e.Band != "" {
			return fmt.Errorf("%s carries a score, a band or a cap", e.Status)
		}
		want := 0
		if e.Status == ExplanationStatusInsufficientComponents {
			want = 1
		}
		if len(e.Components) != want {
			return fmt.Errorf("%s with %d components", e.Status, len(e.Components))
		}
		return nil
	case ExplanationStatusNeutral:
		if len(e.Components) != 0 || s.Denominator != 0 {
			return fmt.Errorf("neutral_no_components requires no components and denominator 0")
		}
		pre = s.Intercept
	case ExplanationStatusCalculated:
		if s.Denominator == 0 {
			return fmt.Errorf("calculated status with denominator 0")
		}
		pre = s.Intercept + s.Scale*s.Numerator/s.Denominator
		var pointsSum, numerator, denominator float64
		for _, c := range e.Components {
			var zSum float64
			for _, t := range c.ZTerms {
				zSum += t.Coefficient * t.Z
			}
			if !explanationClose(zSum, c.Z) {
				return fmt.Errorf("component %s: z %v != sum of z_terms %v", c.Key, c.Z, zSum)
			}
			if !explanationClose(c.Contribution, c.Z*c.WeightNominal) {
				return fmt.Errorf("component %s: contribution mismatch", c.Key)
			}
			if !explanationClose(c.WeightEffective, c.WeightNominal/s.Denominator) {
				return fmt.Errorf("component %s: weight_effective mismatch", c.Key)
			}
			if !explanationClose(c.Points, s.Scale*c.Z*c.WeightEffective) {
				return fmt.Errorf("component %s: points %v != scale*z*weight_effective", c.Key, c.Points)
			}
			pointsSum += c.Points
			numerator += c.Contribution
			denominator += c.WeightNominal
		}
		if !explanationClose(numerator, s.Numerator) || !explanationClose(denominator, s.Denominator) {
			return fmt.Errorf("numerator/denominator do not match components")
		}
		if !explanationClose(pre, s.Intercept+pointsSum) {
			return fmt.Errorf("pre_clip %v != intercept + sum(points) %v", pre, s.Intercept+pointsSum)
		}
	default:
		return fmt.Errorf("unknown status %q", e.Status)
	}
	if !explanationClose(pre, s.PreClip) {
		return fmt.Errorf("pre_clip %v != reconstructed %v", s.PreClip, pre)
	}
	clipped := math.Min(s.Clip[1], math.Max(s.Clip[0], pre))
	if !explanationClose(clipped, s.Clipped) {
		return fmt.Errorf("clipped %v != reconstructed %v", s.Clipped, clipped)
	}
	rounded := int(math.Floor(clipped + 0.5))
	if rounded != s.Rounded || rounded != e.RawScore {
		return fmt.Errorf("rounded %d / steps.rounded %d / raw_score %d disagree", rounded, s.Rounded, e.RawScore)
	}
	v := rounded
	for i, cap := range s.Caps {
		if cap.Before != v {
			return fmt.Errorf("cap %d: before %d != running value %d", i, cap.Before, v)
		}
		want, err := ExplanationCapRule(cap.Stage, cap.Before, cap.Limit)
		if err != nil {
			return fmt.Errorf("cap %d: %w", i, err)
		}
		if cap.After != want {
			return fmt.Errorf("cap %d: after %d != rule result %d", i, cap.After, want)
		}
		v = cap.After
	}
	if v != e.Displayed {
		return fmt.Errorf("displayed %d != reconstructed %d", e.Displayed, v)
	}
	wantBand := "low"
	if e.Displayed >= 80 {
		wantBand = "optimal"
	} else if e.Displayed >= 50 {
		wantBand = "fair"
	}
	if e.Band != wantBand {
		return fmt.Errorf("band %q != %q", e.Band, wantBand)
	}

	pointsToday := map[string]float64{}
	for _, c := range e.Components {
		pointsToday[c.Key] = c.Points
	}
	effectToday := ExplanationCapEffects(s.Caps)
	if err := verifyExplanationMovers("previous_day", e.PreviousDay, e.MoversVsPreviousDay, pointsToday, effectToday, e.Displayed); err != nil {
		return err
	}
	return verifyExplanationMovers("baseline", e.Baseline, e.MoversVsBaseline, pointsToday, effectToday, e.Displayed)
}

func verifyExplanationMovers(name string, cmp *ExplanationComparison, movers []ExplanationMover,
	pointsToday, effectToday map[string]float64, displayed int) error {
	if cmp == nil {
		if len(movers) != 0 {
			return fmt.Errorf("%s: movers present without comparison", name)
		}
		return nil
	}
	pointsBefore := map[string]float64{}
	for _, p := range cmp.Components {
		pointsBefore[p.Key] = p.Points
	}
	effectBefore := map[string]float64{}
	for _, c := range cmp.Caps {
		effectBefore[c.Reason] += c.Effect
	}
	wantComponents := map[string]bool{}
	for k := range pointsToday {
		wantComponents[k] = true
	}
	for k := range pointsBefore {
		wantComponents[k] = true
	}
	wantCaps := map[string]bool{}
	for r := range effectToday {
		wantCaps[r] = true
	}
	for r := range effectBefore {
		wantCaps[r] = true
	}
	if len(movers) == 0 || movers[len(movers)-1].Kind != ExplanationMoverResidual {
		return fmt.Errorf("%s: last mover must be the residual", name)
	}
	residual := movers[len(movers)-1]
	if residual.Key != ExplanationResidualKey {
		return fmt.Errorf("%s: residual key %q", name, residual.Key)
	}
	var sum, previousAbs float64
	seenComponents, seenCaps := map[string]bool{}, map[string]bool{}
	for i, m := range movers[:len(movers)-1] {
		var want float64
		switch m.Kind {
		case ExplanationMoverComponent:
			if seenComponents[m.Key] || !wantComponents[m.Key] {
				return fmt.Errorf("%s: unexpected or duplicate component mover %q", name, m.Key)
			}
			seenComponents[m.Key] = true
			want = pointsToday[m.Key] - pointsBefore[m.Key]
			_, today := pointsToday[m.Key]
			_, before := pointsBefore[m.Key]
			wantNote := ""
			if !today {
				wantNote = ExplanationNoteAbsentToday
			} else if !before {
				wantNote = ExplanationNoteAbsentBefore
			}
			if m.Note != wantNote {
				return fmt.Errorf("%s: component %q note %q, want %q", name, m.Key, m.Note, wantNote)
			}
		case ExplanationMoverCap:
			if seenCaps[m.Key] || !wantCaps[m.Key] {
				return fmt.Errorf("%s: unexpected or duplicate cap mover %q", name, m.Key)
			}
			seenCaps[m.Key] = true
			want = effectToday[m.Key] - effectBefore[m.Key]
			if m.Note != "" {
				return fmt.Errorf("%s: cap mover %q must not carry a note", name, m.Key)
			}
		default:
			return fmt.Errorf("%s: mover %d has kind %q", name, i, m.Kind)
		}
		if !explanationClose(m.DeltaPoints, want) {
			return fmt.Errorf("%s: mover %s %q delta %v, want %v", name, m.Kind, m.Key, m.DeltaPoints, want)
		}
		abs := math.Abs(m.DeltaPoints)
		if i > 0 && abs > previousAbs+explanationTolerance {
			return fmt.Errorf("%s: movers not ordered by |delta| descending at %q", name, m.Key)
		}
		previousAbs = abs
		sum += m.DeltaPoints
	}
	if len(seenComponents) != len(wantComponents) || len(seenCaps) != len(wantCaps) {
		return fmt.Errorf("%s: movers do not cover every component and cap", name)
	}
	wantResidual := float64(displayed-cmp.Displayed) - sum
	if !explanationClose(residual.DeltaPoints, wantResidual) {
		return fmt.Errorf("%s: residual %v, want %v", name, residual.DeltaPoints, wantResidual)
	}
	return nil
}
