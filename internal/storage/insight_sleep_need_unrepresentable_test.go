package storage

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	dbtmetrics "health-receiver/experiments/dbt_metrics"
)

// A receipt whose numbers cannot be represented (a wake minute of 1e14 does not
// fit an integer minute, 1e-400 underflows float8, 1e400 overflows it) must not
// abort the macros of the batch: the value reads as unknown for that receipt
// only and the receipts next to it keep their results.
func TestInsightSleepNeedAndWakeMacrosSurviveUnrepresentableNumbers(t *testing.T) {
	db, done := testDB(t)
	defer done()
	const today = "2026-12-07"
	night := func(off int, hours string) string {
		return fmt.Sprintf(`{"date":%q,"hours":%s,"status":"available","finalization":"final","source":"watch","epoch":"1","algorithm":"v1"}`,
			subtractDays(today, off), hours)
	}
	nights := func(extra ...string) string {
		var parts []string
		for off := 1; off <= 8; off++ {
			parts = append(parts, night(off, fmt.Sprintf("%g", float64(400+off*10)/60)))
		}
		return strings.Join(append(parts, extra...), ",")
	}
	wakes := func(values ...string) string {
		var parts []string
		for i, v := range values {
			parts = append(parts, fmt.Sprintf(`{"date":%q,"minutes":%s}`, subtractDays(today, i+1), v))
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	same := func(n int, v string) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = v
		}
		return out
	}
	receipt := func(history, goal, wake string) string {
		return fmt.Sprintf(`{"sleep_anchor":{"source":"watch","epoch":"1","algorithm":"v1"},"sleep_history":[%s],%s"wake_times":%s}`, history, goal, wake)
	}
	type rcpt struct {
		InputHash string          `json:"input_hash"`
		Inputs    json.RawMessage `json:"inputs"`
		D         string          `json:"d"`
	}
	in := map[string]string{
		"ok":                 receipt(nights(), `"sleep_goal_h":7.5,`, wakes(same(7, "400")...)),
		"usual":              receipt(nights(), "", wakes(same(7, "400")...)),
		"tiny-goal":          receipt(nights(), `"sleep_goal_h":1e-400,`, wakes(same(7, "400")...)),
		"huge-goal":          receipt(nights(), `"sleep_goal_h":1e400,`, wakes(same(7, "400")...)),
		"tiny-night":         receipt(nights(night(9, "1e-400")), "", wakes(same(7, "400")...)),
		"huge-wake":          receipt(nights(), "", wakes(same(7, "1e14")...)),
		"tiny-wake":          receipt(nights(), "", wakes(append(same(6, "400"), "1e-400")...)),
		"tiny-wake-extra":    receipt(nights(), "", wakes(append(same(7, "400"), "1e-400")...)),
		"huge-wake-beyond":   receipt(nights(), "", wakes(same(7, "1e400")...)),
		"wake-just-in-range": receipt(nights(), "", wakes(same(7, "999999999")...)),
	}
	var batch []rcpt
	for name, inputs := range in {
		batch = append(batch, rcpt{name, json.RawMessage(inputs), today})
	}
	payload, err := json.Marshal(batch)
	if err != nil {
		t.Fatal(err)
	}
	relation := `(select * from jsonb_to_recordset($1::jsonb) as x(input_hash text, inputs jsonb, d date))`
	type needOut struct {
		need  *float64
		basis string
		n     int
	}
	needs := map[string]needOut{}
	rows, err := db.pool.Query(t.Context(), `select input_hash, need_h, basis, n from (`+dbtmetrics.InsightSleepNeedSQL(relation)+`) x`, string(payload))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		var o needOut
		if err := rows.Scan(&h, &o.need, &o.basis, &o.n); err != nil {
			t.Fatal(err)
		}
		needs[h] = o
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	type wakeOut struct {
		min *int
		n   int
	}
	wake := map[string]wakeOut{}
	rows, err = db.pool.Query(t.Context(), `select input_hash, wake_min, n from (`+dbtmetrics.InsightTypicalWakeSQL(relation)+`) x`, string(payload))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var h string
		var o wakeOut
		if err := rows.Scan(&h, &o.min, &o.n); err != nil {
			t.Fatal(err)
		}
		wake[h] = o
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(needs) != len(in) || len(wake) != len(in) {
		t.Fatalf("every receipt must get a row: %d needs, %d wakes of %d", len(needs), len(wake), len(in))
	}
	const usual = 7.417 // median of 410..480 minutes (445 min), rounded to three decimals
	wantNeed := func(name string, hours float64, basis string, n int) {
		t.Helper()
		got := needs[name]
		if got.basis != basis || got.n != n || got.need == nil || *got.need < hours-floatTol || *got.need > hours+floatTol {
			t.Errorf("%s: sleep need %+v, want %v %s n=%d", name, got, hours, basis, n)
		}
	}
	wantNeed("ok", 7.5, "goal", 8)
	for _, name := range []string{"usual", "tiny-goal", "huge-goal", "tiny-night"} {
		wantNeed(name, usual, "usual", 8) // an unusable goal or night reads as unknown
	}
	wantWake := func(name string, minutes *int, n int) {
		t.Helper()
		got := wake[name]
		if got.n != n || (minutes == nil) != (got.min == nil) || (minutes != nil && *got.min != *minutes) {
			t.Errorf("%s: typical wake %+v, want %v n=%d", name, got, minutes, n)
		}
	}
	v := func(m int) *int { return &m }
	wantWake("ok", v(400), 7)
	wantWake("huge-wake", nil, 7)          // 1e14 minutes: no integer minute, unknown
	wantWake("tiny-wake", nil, 6)          // the underflowing value is dropped: fewer than seven left
	wantWake("tiny-wake-extra", v(400), 7) // dropped, seven others remain
	wantWake("huge-wake-beyond", nil, 0)   // 1e400 is dropped
	wantWake("wake-just-in-range", v(999999999), 7)
}
