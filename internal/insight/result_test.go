package insight

import (
	"errors"
	"strings"
	"testing"
)

const completePresentation = `{"day_parts":{"morning_until_hour":12,"day_until_hour":19},
 "stand_in":{"same_mode_only":true,"drop_kinds":["trend_positive"],"drop_on_readiness_mismatch":true,"drop_modes":["rest"]},
 "preliminary":{"cap_modes":{"push_hard":"moderate"},"mode":null,"action_id":null},
 "night":{"default_wake_min":420,"bedtime_min":null,"past_from_min":null},
 "update":{"rules":[],"fallback":"other","facts":{"sleep_today_milli":null,"readiness":65}}}`

func TestParseResultAcceptsReadableFormulaVersions(t *testing.T) {
	for _, v := range []int{1, 2, 3, 4, 5, 6, 7, 8} {
		body := `{"schema":"` + SchemaFor(v) + `","policy_rev":"p"`
		if v >= 3 {
			body += `,"presentation":` + completePresentation
		}
		r, err := ParseResult([]byte(body + `}`))
		if err != nil || r.Version != v {
			t.Fatalf("version %d: %+v %v", v, r, err)
		}
	}
	for _, schema := range []string{"insight_day/0", "insight_day/9", "insight_day", "readiness/1", ""} {
		if _, err := ParseResult([]byte(`{"schema":"` + schema + `"}`)); err == nil {
			t.Fatalf("schema %q must be rejected", schema)
		}
	}
	if WriteFormulaVersion != 8 {
		t.Fatalf("the night-baseline freshness release writes insight_day/8, got %d", WriteFormulaVersion)
	}
	// /4 and /5 carry the presentation block like /3: without it the result is unpublished
	if _, err := ParseResult([]byte(`{"schema":"insight_day/4","policy_rev":"p"}`)); !errors.Is(err, ErrIncompletePresentation) {
		t.Fatalf("a /4 result without the presentation block must be rejected, got %v", err)
	}
}

// A /3 result whose presentation block is missing or incomplete is not read:
// zero hours or a stand-in rule that never applies would pass for a valid rule set.
func TestParseResultRejectsAnIncompletePresentation(t *testing.T) {
	parse := func(presentation string) error {
		body := `{"schema":"insight_day/3","policy_rev":"p"`
		if presentation != "" {
			body += `,"presentation":` + presentation
		}
		_, err := ParseResult([]byte(body + `}`))
		return err
	}
	if err := parse(completePresentation); err != nil {
		t.Fatalf("a complete block must read: %v", err)
	}
	for name, block := range map[string]string{
		"missing":          "",
		"empty":            `{}`,
		"empty day parts":  strings.Replace(completePresentation, `"day_parts":{"morning_until_hour":12,"day_until_hour":19}`, `"day_parts":{}`, 1),
		"empty stand-in":   strings.Replace(completePresentation, `"same_mode_only":true,"drop_kinds":["trend_positive"],"drop_on_readiness_mismatch":true,"drop_modes":["rest"]`, ``, 1),
		"no default wake":  strings.Replace(completePresentation, `"default_wake_min":420,`, ``, 1),
		"wake as text":     strings.Replace(completePresentation, `"default_wake_min":420`, `"default_wake_min":"420"`, 1),
		"no readiness":     strings.Replace(completePresentation, `,"readiness":65`, ``, 1),
		"flag as number":   strings.Replace(completePresentation, `"same_mode_only":true`, `"same_mode_only":1`, 1),
		"rules not a list": strings.Replace(completePresentation, `"rules":[]`, `"rules":{}`, 1),
		"mode as number":   strings.Replace(completePresentation, `"drop_modes":["rest"]`, `"drop_modes":[42]`, 1),
		"kind as number":   strings.Replace(completePresentation, `"drop_kinds":["trend_positive"]`, `"drop_kinds":[1]`, 1),
		"cap as number":    strings.Replace(completePresentation, `"push_hard":"moderate"`, `"push_hard":5`, 1),
		"empty rule":       strings.Replace(completePresentation, `"rules":[]`, `"rules":[{}]`, 1),
		"unknown test":     strings.Replace(completePresentation, `"rules":[]`, `"rules":[{"reason":"r","test":"other","key":"k"}]`, 1),
		"rule without key": strings.Replace(completePresentation, `"rules":[]`, `"rules":[{"reason":"r","test":"fact_changed"}]`, 1),
	} {
		if err := parse(block); !errors.Is(err, ErrIncompletePresentation) {
			t.Errorf("%s: must be rejected as an incomplete presentation, got %v", name, err)
		}
	}
}
