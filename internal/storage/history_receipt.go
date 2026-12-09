package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// historyReceiptIdentityPrefix marks health_records.session_id values that
// identify a deep-history chunk. The iOS history upload never sends the Health
// Auto Export session-id header, and session_id is write-only for every other
// sender, so the column carries the chunk identity without a schema change.
const historyReceiptIdentityPrefix = "history:v1:"

// historyReceiptLookback bounds the retry lookup to the newest receipts by
// primary key. A client resends a chunk after a lost response within one
// upload job; a job writes far fewer receipts than this.
const historyReceiptLookback = 100000

// HistoryReceiptIdentity identifies one exact history chunk: the session, the
// chunk number and the body. A 413 split reuses the chunk number with a
// different body and therefore gets a different identity.
func HistoryReceiptIdentity(session string, chunk int, body []byte) string {
	sum := sha256.New()
	sum.Write([]byte(session))
	sum.Write([]byte{0})
	sum.Write([]byte(strconv.Itoa(chunk)))
	sum.Write([]byte{0})
	sum.Write(body)
	return historyReceiptIdentityPrefix + hex.EncodeToString(sum.Sum(nil))
}

// InsertHistoryReceipt stores a history receipt unless an identical chunk was
// already received, atomically per identity: a transaction-scoped advisory
// lock on the tenant schema and identity serializes overlapping identical
// POSTs, so they return the same receipt. The lookup window is only an
// optimization; correctness does not depend on finding the original (the
// writers never let a history receipt replace an ordinary receipt's version).
func (s *DB) InsertHistoryReceipt(ctx context.Context, r Record, identity string) (int64, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('health_history_receipt:' || current_schema() || ':' || $1, 0))`, identity); err != nil {
		return 0, false, err
	}
	unit := &DB{pool: &cacheTransaction{Tx: tx, ctx: ctx}}
	if id, found, err := unit.FindHistoryReceipt(ctx, identity); err != nil || found {
		if err != nil {
			return 0, false, err
		}
		return id, true, tx.Commit(ctx)
	}
	r.SessionID = identity
	r.ProcessingKind = "history"
	id, err := unit.insertRawContext(ctx, r)
	if err != nil {
		return 0, false, err
	}
	return id, false, tx.Commit(ctx)
}

// FindHistoryReceipt returns the original receipt of an identical history
// chunk. A resent chunk then keeps the original receipt identity and
// received_at, so its writes stay ordered before any newer correction (a
// live sync that arrived between the original POST and the retry).
func (s *DB) FindHistoryReceipt(ctx context.Context, identity string) (int64, bool, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM health_records
		 WHERE id > (SELECT COALESCE(MAX(id), 0) FROM health_records) - $2
		   AND session_id = $1 AND processing_kind = 'history'
		 ORDER BY id LIMIT 1`, identity, historyReceiptLookback).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}
