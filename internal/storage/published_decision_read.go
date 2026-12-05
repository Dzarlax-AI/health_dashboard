package storage

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// errPublicationSavepointFailed marks a publication lookup whose SAVEPOINT could
// not be opened, rolled back or released inside a caller's transaction. pgx
// leaves such a parent aborted or in an unknown state, so the error must never
// read as a confirmed rollback of a unit, whatever SQLSTATE it wraps.
var errPublicationSavepointFailed = errors.New("publication lookup savepoint failed; parent transaction must be rolled back")

// withPublishedDecision isolates optional publication lookups on older databases.
// A failed lookup inside an ongoing write must not abort its outer transaction.
func withPublishedDecision[T any](ctx context.Context, s *DB, read func(*DB) (T, bool, error)) (T, bool, error) {
	var result T
	if s.profileGraphSchema != "" {
		return result, false, nil
	}
	var found bool
	var err error
	if tx, ok := s.pool.(*cacheTransaction); ok {
		err = func() error {
			save, beginErr := tx.Begin(ctx)
			if beginErr != nil {
				return fmt.Errorf("%w: begin: %w", errPublicationSavepointFailed, beginErr)
			}
			settled := false
			defer func() {
				if !settled { // a panic in the lookup
					_ = rollbackWithCleanupTimeout(ctx, save)
				}
			}()
			var lookupErr error
			result, found, lookupErr = read(&DB{pool: &cacheTransaction{Tx: save, ctx: ctx}})
			settled = true
			if lookupErr != nil {
				// The work error stays as it is once the savepoint is rolled back.
				if rbErr := rollbackWithCleanupTimeout(ctx, save); rbErr != nil {
					return fmt.Errorf("%w: rollback failed: %w (after: %w)", errPublicationSavepointFailed, rbErr, lookupErr)
				}
				return lookupErr
			}
			if commitErr := save.Commit(ctx); commitErr != nil {
				return fmt.Errorf("%w: release: %w", errPublicationSavepointFailed, commitErr)
			}
			return nil
		}()
	} else {
		result, found, err = read(s)
	}
	// Precedence: an error combined with a savepoint failure (a failed ROLLBACK
	// TO SAVEPOINT wraps the lookup's own ErrNoRows / 42P01) is never a miss.
	if err != nil && maintenanceFatalMarker(err) {
		return result, found, err
	}
	var pgError *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgError) && pgError.Code == "42P01") {
		return result, false, nil
	}
	return result, found, err
}
