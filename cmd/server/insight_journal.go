package main

import (
	"context"
	"errors"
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
	if !tryBindOwnerJournal(ctx, db, reg, schema, key) {
		go func() {
			for delay := time.Second; ; delay = min(2*delay, time.Minute) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(delay):
					if tryBindOwnerJournal(ctx, db, reg, schema, key) {
						return
					}
				}
			}
		}()
	}
}

// Return false only for a failed lookup. A definitive non-owner must not
// poll the registry, and the owner is checked again on every use.
func tryBindOwnerJournal(ctx context.Context, db *storage.DB, reg journalRegistry, schema, key string) bool {
	if registry.IsDeviceKey(key) {
		return true
	}
	bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	marker, err := db.ReadTenantIdentity(bounded)
	if err != nil {
		return false
	}
	if marker.TenantID == uuid.Nil {
		return true
	}
	matches := func(u *registry.User) bool {
		return u != nil && u.IsAdmin && u.DBIsolationReady && u.ProvisioningState == registry.ProvisioningStateActive && u.SchemaName == schema && u.TenantID == marker.TenantID
	}
	u, err := reg.GetByAPIKey(bounded, key)
	if err != nil {
		return errors.Is(err, registry.ErrUserNotFound)
	}
	if matches(u) {
		db.ConfigureInsightJournal(schema, func(check context.Context) bool {
			current, err := reg.GetByAPIKey(check, key)
			return err == nil && matches(current)
		})
	}
	return true
}
