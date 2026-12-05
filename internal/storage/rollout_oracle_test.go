package storage

import (
	"encoding/json"
	"slices"
	"testing"
)

func row(key string, fields ...OracleField) OracleRow { return OracleRow{Key: key, Fields: fields} }

func TestCompareOracleRowsEqual(t *testing.T) {
	a := []OracleRow{row("b", OracleIntField("n", 1)), row("a", OracleTextField("s", "x"), OracleNullField("z"))}
	b := []OracleRow{row("a", OracleTextField("s", "x"), OracleNullField("z")), row("b", OracleIntField("n", 1))}
	diff := CompareOracleRows(a, b)
	if !diff.Equal() || diff.Matched != 2 || diff.FirstDiverging != nil {
		t.Fatalf("%+v", diff)
	}
}

func TestCompareOracleRowsDistinguishesNullZeroAbsent(t *testing.T) {
	cases := []struct {
		name           string
		want, got      []OracleField
		field, reason  string
		wantEx, wantAc string
	}{
		{"null vs zero", []OracleField{OracleNullField("v")}, []OracleField{OracleIntField("v", 0)}, "v", OracleReasonKind, "null", "int:0"},
		{"zero vs null", []OracleField{OracleIntField("v", 0)}, []OracleField{OracleNullField("v")}, "v", OracleReasonKind, "int:0", "null"},
		{"zero vs false", []OracleField{OracleIntField("v", 0)}, []OracleField{OracleBoolField("v", false)}, "v", OracleReasonKind, "int:0", "bool:false"},
		{"empty text vs null", []OracleField{OracleTextField("v", "")}, []OracleField{OracleNullField("v")}, "v", OracleReasonKind, `text:""`, "null"},
		{"absent in actual", []OracleField{OracleIntField("v", 0)}, nil, "v", OracleReasonFieldMissing, "int:0", ""},
		{"null absent in actual", []OracleField{OracleNullField("v")}, nil, "v", OracleReasonFieldMissing, "null", ""},
		{"absent in expected", nil, []OracleField{OracleNullField("v")}, "v", OracleReasonFieldExtra, "", "null"},
		{"value", []OracleField{OracleIntField("v", 1)}, []OracleField{OracleIntField("v", 2)}, "v", OracleReasonValue, "int:1", "int:2"},
	}
	for _, tc := range cases {
		diff := CompareOracleRows([]OracleRow{row("k", tc.want...)}, []OracleRow{row("k", tc.got...)})
		if diff.Mismatched != 1 || diff.Matched != 0 || diff.FirstDiverging == nil {
			t.Fatalf("%s: %+v", tc.name, diff)
		}
		m := *diff.FirstDiverging
		if m.Key != "k" || m.Field != tc.field || m.Reason != tc.reason || m.Expected != tc.wantEx || m.Actual != tc.wantAc {
			t.Fatalf("%s: %+v", tc.name, m)
		}
	}
}

func TestCompareOracleRowsFirstDivergingFieldInDeclaredOrder(t *testing.T) {
	want := row("k", OracleTextField("c", "x"), OracleIntField("a", 1), OracleIntField("b", 1))
	got := row("k", OracleIntField("b", 9), OracleTextField("c", "x"), OracleIntField("a", 7))
	diff := CompareOracleRows([]OracleRow{want}, []OracleRow{got})
	if diff.FirstDiverging == nil || diff.FirstDiverging.Field != "a" {
		t.Fatalf("%+v", diff.FirstDiverging)
	}
}

func TestCompareOracleRowsMissingExtraAndOrder(t *testing.T) {
	want := []OracleRow{row("d", OracleIntField("n", 1)), row("a", OracleIntField("n", 1)), row("c", OracleIntField("n", 1))}
	got := []OracleRow{row("z", OracleIntField("n", 1)), row("a", OracleIntField("n", 2)), row("c", OracleIntField("n", 1)), row("y")}
	diff := CompareOracleRows(want, got)
	if diff.Matched != 1 || diff.Mismatched != 1 || diff.Missing != 1 || diff.Extra != 2 ||
		!slices.Equal(diff.MissingKeys, []string{"d"}) || !slices.Equal(diff.ExtraKeys, []string{"y", "z"}) || diff.Equal() {
		t.Fatalf("%+v", diff)
	}
	if diff.FirstDiverging == nil || diff.FirstDiverging.Key != "a" {
		t.Fatalf("%+v", diff.FirstDiverging)
	}
	// Deterministic: input order does not change the serialized result.
	slices.Reverse(want)
	slices.Reverse(got)
	again, _ := json.Marshal(CompareOracleRows(want, got))
	first, _ := json.Marshal(diff)
	if string(again) != string(first) {
		t.Fatalf("%s != %s", again, first)
	}
}

func TestCompareOracleRowsFloatTolerance(t *testing.T) {
	exact := CompareOracleRows([]OracleRow{row("k", OracleFloatField("f", 1))}, []OracleRow{row("k", OracleFloatField("f", 1.0000001))})
	if exact.Mismatched != 1 {
		t.Fatalf("exact by default: %+v", exact)
	}
	within := CompareOracleRows([]OracleRow{row("k", OracleFloatField("f", 1).WithTolerance(1e-3))}, []OracleRow{row("k", OracleFloatField("f", 1.0000001))})
	if !within.Equal() {
		t.Fatalf("%+v", within)
	}
	outside := CompareOracleRows([]OracleRow{row("k", OracleFloatField("f", 1).WithTolerance(1e-9))}, []OracleRow{row("k", OracleFloatField("f", 1.1))})
	if outside.Mismatched != 1 {
		t.Fatalf("%+v", outside)
	}
	// Tolerance never lets a float equal an int of the same number.
	kind := CompareOracleRows([]OracleRow{row("k", OracleFloatField("f", 1).WithTolerance(5))}, []OracleRow{row("k", OracleIntField("f", 1))})
	if kind.FirstDiverging == nil || kind.FirstDiverging.Reason != OracleReasonKind {
		t.Fatalf("%+v", kind)
	}
}

func TestCompareOracleRowsDuplicateKeysAreReported(t *testing.T) {
	diff := CompareOracleRows([]OracleRow{row("k"), row("k"), row("m")}, []OracleRow{row("k"), row("m")})
	if diff.Equal() || !slices.Equal(diff.DuplicateKeys, []string{"k"}) || diff.Matched != 1 {
		t.Fatalf("%+v", diff)
	}
}

func TestSleepOracleDiffNamesFirstDivergingField(t *testing.T) {
	diff := sleepOracleDiff([]SleepRolloutAuditDay{
		{Date: "2026-01-01", Result: "match", ReadinessOK: true, EnergyBankOK: true},
		{Date: "2026-01-02", Result: "mismatch", ReadinessOK: true, EnergyBankOK: false},
		{Date: "2026-01-03", Result: "missing"},
	})
	if diff.Matched != 1 || diff.Mismatched != 2 || diff.FirstDiverging == nil ||
		diff.FirstDiverging.Key != "2026-01-02" || diff.FirstDiverging.Field != "result" ||
		diff.FirstDiverging.Expected != `text:"match"` || diff.FirstDiverging.Actual != `text:"mismatch"` {
		t.Fatalf("%+v", diff)
	}
}

func TestRolloutNodesListsSleep(t *testing.T) {
	if got := RolloutNodes(); !slices.Equal(got, []RolloutNode{RolloutNodeSleep}) {
		t.Fatal(got)
	}
}

func TestCompareOracleRowsValueDivergenceBeatsLaterDuplicate(t *testing.T) {
	want := row("k", OracleIntField("a", 1), OracleIntField("b", 2))
	got := row("k", OracleIntField("a", 9), OracleIntField("b", 2), OracleIntField("b", 2))
	diff := CompareOracleRows([]OracleRow{want}, []OracleRow{got})
	if diff.FirstDiverging == nil || diff.FirstDiverging.Field != "a" || diff.FirstDiverging.Reason != OracleReasonValue {
		t.Fatalf("%+v", diff.FirstDiverging)
	}
	same := row("k", OracleIntField("a", 1), OracleIntField("b", 2), OracleIntField("b", 2))
	diff = CompareOracleRows([]OracleRow{want}, []OracleRow{same})
	if diff.FirstDiverging == nil || diff.FirstDiverging.Field != "b" || diff.FirstDiverging.Reason != OracleReasonDuplicateField {
		t.Fatalf("%+v", diff.FirstDiverging)
	}
}
