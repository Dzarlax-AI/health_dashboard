package main

import (
	"context"
	"os"
	"time"

	"github.com/google/uuid"
	"health-receiver/internal/registry"
	"health-receiver/internal/storage"
)

type journalRegistry interface {
	GetByAPIKey(context.Context, string) (*registry.User, error)
}

// Only the installation owner's active, isolated profile may capture or
// read private drafts. Admin status alone does not identify the owner.
func configureOwnerJournal(ctx context.Context, db *storage.DB, reg journalRegistry, schema, key string) {
	if key == "" || schema == "" || os.Getenv("HEALTH_INSIGHT_JOURNAL") == "0" {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	marker, err := db.ReadTenantIdentity(bounded)
	if err != nil || marker.TenantID == uuid.Nil {
		return
	}
	verify := func(check context.Context) bool {
		u, err := reg.GetByAPIKey(check, key)
		return err == nil && u != nil && u.IsAdmin && u.DBIsolationReady && u.ProvisioningState == registry.ProvisioningStateActive && u.SchemaName == schema && u.TenantID == marker.TenantID
	}
	if verify(bounded) {
		db.ConfigureInsightJournal(schema, verify)
	}
}
