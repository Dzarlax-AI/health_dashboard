package dbtmetrics

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var deviceKindCases = []struct{ name, kind string }{
	{"Apple Watch — Профиль", "watch"},
	{"Apple Watch — Alexey", "watch"},
	{"Alexey’s Ultra", "watch"},
	{"Ultrahuman Ring", "ring"},
	{"RingConn", "ring"},
	{"My ring", "ring"},
	{"Oura", "ring"},
	{"Bringer", "other"},
	{"iPhone 16 pro", "phone"},
	{"iPhone (Профиль)", "phone"},
	{"Galaxy Watch", "watch"},
	{"StepsApp", "other"},
	{"Withings", "other"},
	{"", "other"},
}

func TestDeviceKind(t *testing.T) {
	for _, c := range deviceKindCases {
		if got := DeviceKind(c.name); got != c.kind {
			t.Errorf("DeviceKind(%q) = %s, want %s", c.name, got, c.kind)
		}
	}
}

// The Go mirror and the SQL rule must agree on every name.
func TestDeviceKindSQLMatchesGo(t *testing.T) {
	dsn := os.Getenv("READINESS_TEST_DSN")
	if os.Getenv("HEALTH_DB_TESTS") != "1" || dsn == "" {
		t.Skip("set HEALTH_DB_TESTS=1 and READINESS_TEST_DSN")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `create temp table metric_sources (source_name text, device_kind text);
		insert into metric_sources values ('Renamed', 'watch'), ('iPhone of Ultra', 'phone'), ('iPhone undecided', null)`); err != nil {
		t.Fatal(err)
	}
	// The reported kind wins over the name; an unqualified column named like
	// the caller's still means the caller's row.
	for name, want := range map[string]string{"Renamed": "watch", "iPhone of Ultra": "phone", "iPhone undecided": "phone", "Unknown": "other"} {
		var got string
		if err := conn.QueryRow(ctx, "select "+DeviceKindSQL("source")+" from (select $1::text as source) s", name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("reported %q: %s, want %s", name, got, want)
		}
	}
	if strings.Contains(DeviceKindSQL("x"), "{{") {
		t.Fatal("unresolved template in device kind SQL")
	}
	for _, c := range deviceKindCases {
		var got string
		if err := conn.QueryRow(ctx, "select "+DeviceKindSQL("$1::text"), c.name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.kind || DeviceKind(c.name) != got {
			t.Errorf("%q: sql=%s go=%s want=%s", c.name, got, DeviceKind(c.name), c.kind)
		}
	}
}

func TestReportedDeviceKind(t *testing.T) {
	for _, c := range []struct{ bundle, product, kind string }{
		{"com.apple.health", "Watch7,5", "watch"},
		{"com.apple.health.0F0F", "iPhone17,1", "phone"},
		{"com.apple.health", "", ""},
		{"", "Watch7,5", ""},
		{"com.example.ringconn.app", "iPhone17,1", "ring"},
		{"com.example.tracker", "iPhone17,1", ""},
		{"com.apple.healthy", "Watch7,5", ""},
	} {
		if got := ReportedDeviceKind(c.bundle, c.product); got != c.kind {
			t.Errorf("ReportedDeviceKind(%q, %q) = %q, want %q", c.bundle, c.product, got, c.kind)
		}
	}
}
