package screens

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	clientapi "health-receiver/internal/api"
	"health-receiver/internal/health"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func fixtureNights(withLatest string) []clientapi.SleepNight {
	mk := func(date string, asleep, deep, core, rem, awake float64) clientapi.SleepNight {
		return clientapi.SleepNight{Date: date, AsleepHours: f(asleep), DeepHours: f(deep), CoreHours: f(core), REMHours: f(rem), AwakeHours: f(awake)}
	}
	nights := []clientapi.SleepNight{
		mk("2026-12-09", 6.8, 1.0, 4.2, 1.6, 0.3),
		mk("2026-12-10", 7.52, 1.1, 4.0, 2.4, 0.2),
	}
	if withLatest != "" {
		nights = append(nights, mk(withLatest, 6.97, 1.2, 4.1, 1.67, 0.4))
	}
	return nights
}

// TestSleepFixturesMatchComposer rebuilds the server fixtures the iOS app
// tests against from synthetic inputs. UPDATE_SCREEN_FIXTURES=1 rewrites them.
func TestSleepFixturesMatchComposer(t *testing.T) {
	full := func(date string) clientapi.SleepNight {
		n := night(date)
		n.AwakeHours = f(0.4)
		return n
	}
	latest := full("2026-12-11")
	older := full("2026-12-08")
	provisional := comparison(418, 460)
	provisional.Finalization = health.NightFinalProvisional
	notMeasured := clientapi.SleepNight{Date: "2026-12-11", AsleepHours: f(7.5), UnspecifiedHours: f(7.5), Efficiency: f(91), AwakeHours: f(0.4),
		Source: s("RingConn"), StagesMeasured: b(false)}
	ringNights := []clientapi.SleepNight{{Date: "2026-12-10", AsleepHours: f(7.2), UnspecifiedHours: f(7.2)}, notMeasured}
	noRef := &health.SleepDurationComparison{Status: health.SleepComparisonInsufficient, Finalization: "final"}

	cases := map[string]SleepInput{
		"sleep_full.json":                {Latest: &latest, Comparison: comparison(418, 460), Nights: fixtureNights("2026-12-11")},
		"sleep_preliminary.json":         {Latest: &latest, Comparison: provisional, Nights: fixtureNights("2026-12-11")},
		"sleep_no_reference.json":        {Latest: &latest, Comparison: noRef, Nights: fixtureNights("2026-12-11")},
		"sleep_latest_older.json":        {Latest: &older, Comparison: comparison(418, 460), Nights: fixtureNights("")},
		"sleep_stages_not_measured.json": {Latest: &notMeasured, Comparison: comparison(450, 460), Nights: ringNights},
		"sleep_empty.json":               {},
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			in.Lang, in.GeneratedAt = "ru", now
			view := BuildSleep(in)
			if err := view.Validate(); err != nil {
				t.Fatalf("validate: %v", err)
			}
			var out bytes.Buffer
			enc := json.NewEncoder(&out)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			if err := enc.Encode(view); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("..", "api", "testdata", "screens", name)
			if os.Getenv("UPDATE_SCREEN_FIXTURES") == "1" {
				if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(want, out.Bytes()) {
				t.Fatalf("%s differs from the composer output; rerun with UPDATE_SCREEN_FIXTURES=1 after review", name)
			}
		})
	}
}
