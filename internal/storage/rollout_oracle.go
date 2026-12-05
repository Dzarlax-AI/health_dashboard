package storage

import (
	"fmt"
	"math"
	"slices"
	"strconv"
)

// OracleKind is the type of one compared value. A null is a kind of its own,
// so NULL, 0, "" and false never compare equal to each other.
type OracleKind string

const (
	OracleInt   OracleKind = "int"
	OracleFloat OracleKind = "float"
	OracleText  OracleKind = "text"
	OracleBool  OracleKind = "bool"
	OracleNull  OracleKind = "null"
)

// OracleField is one typed business field of a row. Build it with the
// constructors; only the member that matches Kind is meaningful.
type OracleField struct {
	Name      string     `json:"name"`
	Kind      OracleKind `json:"kind"`
	i         int64
	f         float64
	s         string
	b         bool
	tolerance float64
}

func OracleIntField(name string, v int64) OracleField {
	return OracleField{Name: name, Kind: OracleInt, i: v}
}

// OracleFloatField compares exactly. Use WithTolerance for an absolute
// tolerance on this field only.
func OracleFloatField(name string, v float64) OracleField {
	return OracleField{Name: name, Kind: OracleFloat, f: v}
}

func OracleTextField(name, v string) OracleField {
	return OracleField{Name: name, Kind: OracleText, s: v}
}

func OracleBoolField(name string, v bool) OracleField {
	return OracleField{Name: name, Kind: OracleBool, b: v}
}

func OracleNullField(name string) OracleField {
	return OracleField{Name: name, Kind: OracleNull}
}

// WithTolerance sets an absolute tolerance, meaningful for float fields only.
// The expected side's tolerance is the one applied.
func (f OracleField) WithTolerance(tolerance float64) OracleField {
	f.tolerance = tolerance
	return f
}

// String renders the value together with its kind so that 0 and NULL differ
// in a report.
func (f OracleField) String() string {
	switch f.Kind {
	case OracleInt:
		return "int:" + strconv.FormatInt(f.i, 10)
	case OracleFloat:
		return "float:" + strconv.FormatFloat(f.f, 'g', -1, 64)
	case OracleText:
		return "text:" + strconv.Quote(f.s)
	case OracleBool:
		return "bool:" + strconv.FormatBool(f.b)
	case OracleNull:
		return "null"
	}
	return "invalid:" + string(f.Kind)
}

func (f OracleField) equal(other OracleField) bool {
	if f.Kind != other.Kind {
		return false
	}
	switch f.Kind {
	case OracleInt:
		return f.i == other.i
	case OracleFloat:
		if math.IsNaN(f.f) || math.IsNaN(other.f) {
			return math.IsNaN(f.f) && math.IsNaN(other.f)
		}
		if f.f == other.f {
			return true
		}
		return f.tolerance > 0 && math.Abs(f.f-other.f) <= f.tolerance
	case OracleText:
		return f.s == other.s
	case OracleBool:
		return f.b == other.b
	case OracleNull:
		return true
	}
	return false
}

// OracleRow is one keyed record; Fields keep their declared order.
type OracleRow struct {
	Key    string
	Fields []OracleField
}

const (
	OracleReasonValue          = "value"
	OracleReasonKind           = "kind"
	OracleReasonFieldMissing   = "field_missing"
	OracleReasonFieldExtra     = "field_extra"
	OracleReasonDuplicateField = "duplicate_field"
)

// OracleMismatch names the first diverging field of one key. Expected and
// Actual are the typed renderings; an absent side is empty.
type OracleMismatch struct {
	Key      string `json:"key"`
	Field    string `json:"field"`
	Reason   string `json:"reason"`
	Expected string `json:"expected"`
	Actual   string `json:"actual"`
}

// OracleDiff is the comparison result. Everything is ordered by key.
type OracleDiff struct {
	Matched        int              `json:"matched"`
	Mismatched     int              `json:"mismatched"`
	Missing        int              `json:"missing"` // expected keys the actual side lacks
	Extra          int              `json:"extra"`   // actual keys the oracle does not have
	MissingKeys    []string         `json:"missing_keys,omitempty"`
	ExtraKeys      []string         `json:"extra_keys,omitempty"`
	DuplicateKeys  []string         `json:"duplicate_keys,omitempty"`
	Mismatches     []OracleMismatch `json:"mismatches,omitempty"`
	FirstDiverging *OracleMismatch  `json:"first_diverging,omitempty"` // first by key order
}

// Equal reports whether the two sides agree on every key and field.
func (d OracleDiff) Equal() bool {
	return d.Mismatched == 0 && d.Missing == 0 && d.Extra == 0 && len(d.DuplicateKeys) == 0
}

// CompareOracleRows compares by key and typed field. A duplicated key on
// either side is reported and excluded from the counts instead of being
// resolved silently.
func CompareOracleRows(expected, actual []OracleRow) OracleDiff {
	var diff OracleDiff
	want, wantDup := indexOracleRows(expected)
	got, gotDup := indexOracleRows(actual)
	duplicates := map[string]bool{}
	for _, key := range append(wantDup, gotDup...) {
		duplicates[key] = true
	}
	for key := range duplicates {
		diff.DuplicateKeys = append(diff.DuplicateKeys, key)
	}
	slices.Sort(diff.DuplicateKeys)

	keys := make([]string, 0, len(want)+len(got))
	for key := range want {
		keys = append(keys, key)
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		if duplicates[key] {
			continue
		}
		w, inWant := want[key]
		g, inGot := got[key]
		switch {
		case !inGot:
			diff.Missing++
			diff.MissingKeys = append(diff.MissingKeys, key)
		case !inWant:
			diff.Extra++
			diff.ExtraKeys = append(diff.ExtraKeys, key)
		default:
			if m := firstOracleMismatch(key, w.Fields, g.Fields); m != nil {
				diff.Mismatched++
				diff.Mismatches = append(diff.Mismatches, *m)
			} else {
				diff.Matched++
			}
		}
	}
	if len(diff.Mismatches) > 0 {
		first := diff.Mismatches[0]
		diff.FirstDiverging = &first
	}
	return diff
}

func indexOracleRows(rows []OracleRow) (map[string]OracleRow, []string) {
	index := make(map[string]OracleRow, len(rows))
	var duplicates []string
	for _, row := range rows {
		if _, ok := index[row.Key]; ok {
			duplicates = append(duplicates, row.Key)
			continue
		}
		index[row.Key] = row
	}
	return index, duplicates
}

// firstOracleMismatch walks the expected fields in declared order, then the
// actual-only fields in their order.
func firstOracleMismatch(key string, expected, actual []OracleField) *OracleMismatch {
	// A duplicate actual field is reported only after the declared-order walk,
	// so an earlier value divergence is still the first one named.
	byName := make(map[string]OracleField, len(actual))
	var duplicate *OracleField
	for i, f := range actual {
		if _, ok := byName[f.Name]; ok {
			if duplicate == nil {
				duplicate = &actual[i]
			}
			continue
		}
		byName[f.Name] = f
	}
	seen := make(map[string]bool, len(expected))
	for _, w := range expected {
		if seen[w.Name] {
			return &OracleMismatch{Key: key, Field: w.Name, Reason: OracleReasonDuplicateField, Expected: w.String()}
		}
		seen[w.Name] = true
		g, ok := byName[w.Name]
		switch {
		case !ok:
			return &OracleMismatch{Key: key, Field: w.Name, Reason: OracleReasonFieldMissing, Expected: w.String()}
		case w.Kind != g.Kind:
			return &OracleMismatch{Key: key, Field: w.Name, Reason: OracleReasonKind, Expected: w.String(), Actual: g.String()}
		case !w.equal(g):
			return &OracleMismatch{Key: key, Field: w.Name, Reason: OracleReasonValue, Expected: w.String(), Actual: g.String()}
		}
	}
	if duplicate != nil {
		return &OracleMismatch{Key: key, Field: duplicate.Name, Reason: OracleReasonDuplicateField, Actual: duplicate.String()}
	}
	for _, g := range actual {
		if !seen[g.Name] {
			return &OracleMismatch{Key: key, Field: g.Name, Reason: OracleReasonFieldExtra, Actual: g.String()}
		}
	}
	return nil
}

// sleepOracleDiff compares each audited date against the oracle's expectation
// (the Go recomputation agrees with the prepared result). Key is the date;
// fields are result, readiness_ok, energy_bank_ok in that order.
func sleepOracleDiff(days []SleepRolloutAuditDay) OracleDiff {
	expected := make([]OracleRow, 0, len(days))
	actual := make([]OracleRow, 0, len(days))
	for _, day := range days {
		expected = append(expected, OracleRow{Key: day.Date, Fields: []OracleField{
			OracleTextField("result", "match"), OracleBoolField("readiness_ok", true), OracleBoolField("energy_bank_ok", true)}})
		actual = append(actual, OracleRow{Key: day.Date, Fields: []OracleField{
			OracleTextField("result", day.Result), OracleBoolField("readiness_ok", day.ReadinessOK), OracleBoolField("energy_bank_ok", day.EnergyBankOK)}})
	}
	return CompareOracleRows(expected, actual)
}

// String is a one-line summary for logs.
func (d OracleDiff) String() string {
	return fmt.Sprintf("matched=%d mismatched=%d missing=%d extra=%d", d.Matched, d.Mismatched, d.Missing, d.Extra)
}

// RolloutNodes lists the registered nodes in name order.
func RolloutNodes() []RolloutNode {
	nodes := make([]RolloutNode, 0, len(rolloutProducers))
	for node := range rolloutProducers {
		nodes = append(nodes, node)
	}
	slices.Sort(nodes)
	return nodes
}
