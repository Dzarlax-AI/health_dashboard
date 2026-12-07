package health

// D6 production parity, illness classification part. The Go classifier
// (ComputeIllnessSuspicion) is a test-only oracle in this package, so the
// storage harness (internal/storage/prod_parity_d6_test.go) exports the
// macro-built evidence of every date to a private JSONL file and this test
// classifies each document with the oracle and with the illness_*_v1 macros.
//
//	HEALTH_D6_PARITY=1 HEALTH_D6_ILLNESS_IN=/private/scratch/ill.jsonl \
//	READINESS_TEST_DSN=postgres://postgres@127.0.0.1:55434/d6?sslmode=disable \
//	go test ./internal/health -run '^TestD6IllnessClassificationParity$'
//
// Only counts per profile are logged; nothing is written.

import (
	"bufio"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"testing"
)

func TestD6IllnessClassificationParity(t *testing.T) {
	path := os.Getenv("HEALTH_D6_ILLNESS_IN")
	if os.Getenv("HEALTH_D6_PARITY") != "1" || path == "" {
		t.Skip("D6 production parity: opt-in, local evidence export only")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	conn := parityConn(t)
	type tally struct{ compared, exact, mismatch int }
	counts := map[string]*tally{}
	confidences := map[string]map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var doc struct {
			Schema   string               `json:"schema"`
			Date     string               `json:"date"`
			Evidence IllnessEvidenceInput `json:"evidence"`
		}
		if err := json.Unmarshal(sc.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		c := counts[doc.Schema]
		if c == nil {
			c = &tally{}
			counts[doc.Schema] = c
			confidences[doc.Schema] = map[string]int{}
		}
		want := ComputeIllnessSuspicion(cloneIllnessInput(doc.Evidence))
		got := macroIllness(t, conn, cloneIllnessInput(doc.Evidence))
		c.compared++
		confidences[doc.Schema][got.Confidence+"/"+got.Pattern]++
		if reflect.DeepEqual(got, want) {
			c.exact++
			continue
		}
		c.mismatch++
		if c.mismatch <= 5 {
			wj, _ := json.Marshal(map[string]any{"confidence": want.Confidence, "pattern": want.Pattern})
			gj, _ := json.Marshal(map[string]any{"confidence": got.Confidence, "pattern": got.Pattern})
			t.Logf("%s %s: oracle %s macro %s", doc.Schema, doc.Date, wj, gj)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	schemas := make([]string, 0, len(counts))
	for s := range counts {
		schemas = append(schemas, s)
	}
	sort.Strings(schemas)
	for _, s := range schemas {
		c := counts[s]
		t.Logf("%-14s illness_classification compared=%d exact=%d mismatch=%d outcomes=%v", s, c.compared, c.exact, c.mismatch, confidences[s])
	}
}
