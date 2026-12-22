package storage

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// A score version the worker does not list is blocked as unsupported_formula, and one
// the native catalog does not pin is never read: both must move with ScoreVersion.
func TestScoreVersionIsPublishedAndReadByTheWorker(t *testing.T) {
	for path, want := range map[string]string{
		"../../experiments/dbt_metrics/scripts/tenant_aggregate_worker.py":    fmt.Sprintf(`("readiness", %d): "hdbt_w_readiness"`, ScoreVersion),
		"../../experiments/dbt_metrics/macros/native_published_decisions.sql": fmt.Sprintf(`p.metric='readiness' and p.formula_version=%d`, ScoreVersion),
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), want) {
			t.Errorf("%s does not contain %s", path, want)
		}
	}
}
