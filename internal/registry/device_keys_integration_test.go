package registry

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func TestDeviceExchangeAndRevocation(t *testing.T) {
	r, ctx := newEmptyTestRegistry(t)
	// The registry role finds its own schema by "$user", and PostgreSQL then prints
	// table names without it. The contract holds the qualified names.
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `SET LOCAL search_path = pg_catalog`); err == nil {
		err = VerifySchemaContract(ctx, tx)
	}
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	u, err := r.CreateLegacyUser(ctx, CreateUserReq{Username: "device_owner", IsAdmin: true})
	if err != nil {
		t.Fatal(err)
	}
	verifier := strings.Repeat("v", 43)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	create := func() string {
		t.Helper()
		code, err := r.CreateDeviceCode(ctx, u.Username, challenge, "Test phone", "read")
		if err != nil || len(code) != 64 {
			t.Fatal("create code failed", err)
		}
		return code
	}
	expired := create()
	if _, err := r.pool.Exec(ctx, `UPDATE health_registry.device_codes SET expires_at=now() WHERE code_hash=$1`, sessionDigest(expired)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.ExchangeDeviceCode(ctx, expired, verifier); err == nil {
		t.Fatal("accepted expired code")
	}
	code := create()
	var lifetime bool
	if err := r.pool.QueryRow(ctx, `SELECT expires_at BETWEEN now()+interval '110 seconds' AND now()+interval '2 minutes'
		FROM health_registry.device_codes WHERE code_hash=$1`, sessionDigest(code)).Scan(&lifetime); err != nil || !lifetime {
		t.Fatal("code lifetime", err)
	}
	if _, _, err := r.ExchangeDeviceCode(ctx, code, strings.Repeat("w", 43)); err == nil {
		t.Fatal("accepted wrong verifier")
	}
	keys := make(chan string, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			key, _, _ := r.ExchangeDeviceCode(ctx, code, verifier)
			keys <- key
		}()
	}
	close(start)
	first, second := <-keys, <-keys
	if (first == "") == (second == "") {
		t.Fatal("expected one successful exchange")
	}
	key := first + second
	if !IsDeviceKey(key) || len(key) != 68 {
		t.Fatal("bad device key format")
	}
	if _, _, err := r.ExchangeDeviceCode(ctx, code, verifier); err == nil {
		t.Fatal("replayed code")
	}
	if _, err := r.GetByAPIKey(ctx, key); err == nil {
		t.Fatal("device accepted as shared key")
	}
	d, err := r.GetDeviceKey(ctx, key)
	if err != nil || d.Username != u.Username || d.Schema != u.SchemaName || d.Scope != "read" {
		t.Fatal("wrong principal", err)
	}
	var used time.Time
	if err := r.pool.QueryRow(ctx, `SELECT last_used_at FROM health_registry.device_keys WHERE key_hash=$1`, sessionDigest(key)).Scan(&used); err != nil {
		t.Fatal(err)
	}
	if err := r.RevokeDevice(ctx, "someone_else", d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetDeviceKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	list, err := r.Devices(ctx, u.Username)
	if err != nil || len(list) != 1 || list[0].LastUsedAt == nil || !list[0].LastUsedAt.Equal(used) {
		t.Fatal("usage was not throttled", err)
	}
	other, _, err := r.ExchangeDeviceCode(ctx, create(), verifier)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RevokeDevice(ctx, u.Username, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetDeviceKey(ctx, key); err == nil {
		t.Fatal("accepted revoked key")
	}
	if _, err := r.GetDeviceKey(ctx, other); err != nil {
		t.Fatal("unrelated key revoked", err)
	}
	unused, _, err := r.ExchangeDeviceCode(ctx, create(), verifier)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `UPDATE health_registry.device_keys SET created_at=now()-interval '2 days',last_used_at=last_used_at-interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetDeviceKey(ctx, unused); err == nil {
		t.Fatal("late activation")
	}
	if err := r.CleanupDevices(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.GetDeviceKey(ctx, other); err != nil {
		t.Fatal("used key expired", err)
	}
	var gone bool
	if err := r.pool.QueryRow(ctx, `SELECT NOT EXISTS(SELECT FROM health_registry.device_keys WHERE key_hash=$1)
		AND NOT EXISTS(SELECT FROM health_registry.device_codes WHERE code_hash=$2)`, sessionDigest(unused), sessionDigest(expired)).Scan(&gone); err != nil || !gone {
		t.Fatal("cleanup", err)
	}
}
