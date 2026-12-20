package registry

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
)

func IsDeviceKey(key string) bool { return strings.HasPrefix(key, "hdk_") }

type DeviceAccess struct {
	ID       uuid.UUID
	Username string
	Schema   string
	Scope    string
}

// Never cache a grant between requests. Only the usage timestamp is throttled.
func (r *Registry) GetDeviceKey(ctx context.Context, key string) (DeviceAccess, error) {
	var d DeviceAccess
	if r == nil || !IsDeviceKey(key) {
		return d, ErrUserNotFound
	}
	err := r.pool.QueryRow(ctx, `
		WITH active AS (
			SELECT k.id, k.username, k.scope, u.schema_name
			FROM health_registry.device_keys k JOIN health_registry.users u USING (username)
			WHERE k.key_hash=$1 AND k.revoked_at IS NULL AND u.provisioning_state='active'
			  AND (k.last_used_at IS NOT NULL OR k.created_at > now() - interval '1 hour')
		), touch AS (
			UPDATE health_registry.device_keys SET last_used_at=now()
			WHERE id IN (SELECT id FROM active) AND revoked_at IS NULL
			  AND (last_used_at IS NULL OR last_used_at <= now() - interval '1 hour')
		)
		SELECT id, username, schema_name, scope FROM active`, sessionDigest(key)).
		Scan(&d.ID, &d.Username, &d.Schema, &d.Scope)
	return d, err
}

type Device struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Scope      string     `json:"scope" jsonschema:"enum=read,enum=full"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func (r *Registry) Devices(ctx context.Context, username string) ([]Device, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, name, scope, created_at, last_used_at FROM health_registry.device_keys
		WHERE username=$1 AND revoked_at IS NULL
		  AND (last_used_at IS NOT NULL OR created_at > now() - interval '1 hour')
		ORDER BY created_at DESC, id`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var d Device
		if err := rows.Scan(&d.ID, &d.Name, &d.Scope, &d.CreatedAt, &d.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *Registry) RevokeDevice(ctx context.Context, username string, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE health_registry.device_keys SET revoked_at=now()
		WHERE username=$1 AND id=$2 AND revoked_at IS NULL`, username, id)
	return err
}

// RevokedDevices lists the revoked device ids of each active profile by schema.
func (r *Registry) RevokedDevices(ctx context.Context) (map[string][]uuid.UUID, error) {
	rows, err := r.pool.Query(ctx, `SELECT u.schema_name, k.id FROM health_registry.device_keys k
		JOIN health_registry.users u USING (username) WHERE k.revoked_at IS NOT NULL AND u.provisioning_state='active'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]uuid.UUID{}
	for rows.Next() {
		var schema string
		var id uuid.UUID
		if err := rows.Scan(&schema, &id); err != nil {
			return nil, err
		}
		out[schema] = append(out[schema], id)
	}
	return out, rows.Err()
}

func (r *Registry) CleanupDevices(ctx context.Context) error {
	_, err := r.pool.Exec(ctx, `WITH expired AS (
		DELETE FROM health_registry.device_codes WHERE expires_at <= now()
	) DELETE FROM health_registry.device_keys WHERE last_used_at IS NULL AND created_at <= now() - interval '1 hour'`)
	return err
}

var verifierPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

func ValidDeviceChallenge(challenge string) bool {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
	return len(challenge) == 43 && err == nil && len(decoded) == sha256.Size
}

func (r *Registry) CreateDeviceCode(ctx context.Context, username, challenge, name, scope string) (string, error) {
	if !ValidDeviceChallenge(challenge) {
		return "", errors.New("invalid device challenge")
	}
	code, err := generateSessionToken()
	if err != nil {
		return "", err
	}
	tag, err := r.pool.Exec(ctx, `INSERT INTO health_registry.device_codes
		(code_hash,username,challenge,name,scope,expires_at)
		SELECT $1,username,$3,$4,$5,now()+interval '2 minutes'
		FROM health_registry.users WHERE username=$2 AND provisioning_state='active'`,
		sessionDigest(code), username, challenge, name, scope)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() != 1 {
		return "", ErrUserNotFound
	}
	return code, nil
}

func (r *Registry) ExchangeDeviceCode(ctx context.Context, code, verifier string) (string, DeviceAccess, error) {
	var d DeviceAccess
	if len(code) != 64 || !verifierPattern.MatchString(verifier) {
		return "", d, errors.New("invalid device exchange")
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	token, err := generateSessionToken()
	if err != nil {
		return "", d, err
	}
	key := "hdk_" + token
	// Consume and issue in one statement. A competing exchange gets no row.
	err = r.pool.QueryRow(ctx, `
		WITH claimed AS (
			UPDATE health_registry.device_codes c SET used_at=now()
			FROM health_registry.users u
			WHERE c.code_hash=$1 AND c.challenge=$2 AND c.used_at IS NULL AND c.expires_at>now()
			  AND u.username=c.username AND u.provisioning_state='active'
			RETURNING c.username,c.name,c.scope
		)
		INSERT INTO health_registry.device_keys (username,name,scope,key_hash)
		SELECT username,name,scope,$3 FROM claimed
		RETURNING id,username,scope`, sessionDigest(code), challenge, sessionDigest(key)).
		Scan(&d.ID, &d.Username, &d.Scope)
	if err != nil {
		return "", DeviceAccess{}, err
	}
	return key, d, nil
}
