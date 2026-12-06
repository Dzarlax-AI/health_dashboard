package storage

import (
	"encoding/json"
	"testing"
)

func TestReportHistoryJSONKeepsDeprecatedRichBody(t *testing.T) {
	raw, err := json.Marshal(ReportHistory{PlainBody: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if got, ok := m["rich_body"]; !ok || string(got) != `""` {
		t.Fatalf("rich_body = %s (present=%v), want an always-present empty string", got, ok)
	}
}
