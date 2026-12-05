// Package rolloutcli holds the connection setup shared by the operator
// commands that audit and switch a tenant through its restricted login.
package rolloutcli

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"health-receiver/internal/storage"
	"health-receiver/internal/tenants"
)

// OpenTenant connects as the tenant's own PostgreSQL role and verifies the
// schema identity. The DSN must name the expected tenant's login on a single
// local Unix socket; the caller owns Close.
func OpenTenant(ctx context.Context, dsn, tenant, schema string) (*storage.DB, uuid.UUID, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, uuid.Nil, errors.New("invalid database configuration")
	}
	if !filepath.IsAbs(config.ConnConfig.Host) || len(config.ConnConfig.Fallbacks) != 0 {
		return nil, uuid.Nil, errors.New("the database must use a single local PostgreSQL Unix socket")
	}
	tenantID, err := uuid.Parse(tenant)
	if err != nil || tenantID == uuid.Nil || config.ConnConfig.User != tenants.TenantRoleName(tenantID) {
		return nil, uuid.Nil, errors.New("server audit requires the expected tenant's PostgreSQL login")
	}
	db, err := storage.NewRestrictedTenant(ctx, dsn, config.ConnConfig.User, config.ConnConfig.Password, schema)
	if err != nil {
		return nil, uuid.Nil, err
	}
	if err := db.AssertIdentity(ctx, config.ConnConfig.User, schema); err != nil {
		db.Close()
		return nil, uuid.Nil, err
	}
	return db, tenantID, nil
}
