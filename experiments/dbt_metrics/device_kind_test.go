package dbtmetrics

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var deviceKindCases = []struct{ name, kind string }{
	{"Apple Watch — Мария", "watch"},
	{"Apple Watch — Alexey", "watch"},
	{"Alexey’s Ultra", "watch"},
	{"Ultrahuman Ring", "ring"},
	{"RingConn", "ring"},
	{"My ring", "ring"},
	{"Oura", "ring"},
	{"Bringer", "other"},
	{"iPhone 16 pro", "phone"},
	{"iPhone (Мария)", "phone"},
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
