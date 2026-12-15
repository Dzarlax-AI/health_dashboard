package mcpserver

import (
	"context"
	"health-receiver/internal/ctxdb"
	"health-receiver/internal/storage"
	"testing"
)

func TestPatternTenant(t *testing.T) {
	a, b := new(storage.DB), new(storage.DB)
	ctx := context.Background()
	for _, db := range []*storage.DB{a, b} {
		called := 0
		read := func(context.Context) ([]storage.Pattern, error) {
			called++
			return []storage.Pattern{{Kind: "sleep"}}, nil
		}
		for _, bad := range []context.Context{ctx, ctxdb.WithDB(ctx, a, "other"), ctxdb.WithDB(ctx, b, "other")} {
			if _, err := callPatterns(bad, db, "tenant", read); err == nil {
				t.Fatal("context accepted")
			}
		}
		other := b
		if db == b {
			other = a
		}
		if _, err := callPatterns(ctxdb.WithDB(ctx, other, "tenant"), db, "tenant", read); err == nil {
			t.Fatal("wrong DB")
		}
		out, err := callPatterns(ctxdb.WithDB(ctx, db, "tenant"), db, "tenant", read)
		if err != nil || len(out) != 1 || out[0].Kind != "sleep" || called != 1 {
			t.Fatal(out, err, called)
		}
	}
}
