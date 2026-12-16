package signatures

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/objectstore"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const purgeAttempts = 3

// purgeBackoff is the longest first wait between delete attempts; it doubles each time. A variable
// so tests can shorten it.
var purgeBackoff = 500 * time.Millisecond

// Column is a jsonb column that holds approvals, in a table with a tenant_id. Both names are
// constants from the caller, never user input.
type Column struct{ Table, Name string }

// PurgeTenant deletes the tenant's signature copies from object storage. Run it on a confirmed
// tenant purge, before the rows go: the copies' keys are read from the jsonb columns that hold
// approvals. A copy that cannot be deleted is logged and left, and never stops the
// purge.
func (s *Service) PurgeTenant(ctx context.Context, db *sql.DB, tenantID uuid.UUID, columns ...Column) {
	if s == nil || s.store == nil || db == nil || tenantID == uuid.Nil {
		return
	}
	keys := map[string]bool{}
	for _, col := range columns {
		if err := collectKeys(ctx, db, col, tenantID, keys); err != nil {
			s.log.Warn("tenant purge: signature copies not listed",
				zap.String("tenant_id", tenantID.String()), zap.String("table", col.Table), zap.Error(err))
		}
	}
	if n := s.deleteCopies(ctx, tenantID, keys); n > 0 {
		s.log.Info("tenant purge: signature copies deleted", zap.String("tenant_id", tenantID.String()), zap.Int("copies", n))
	}
}

// collectKeys adds the signature keys found in one column, at any depth: an approval can sit in the
// record's metadata itself or inside a nested decision, its history or a list of approvers.
func collectKeys(ctx context.Context, db *sql.DB, col Column, tenantID uuid.UUID, keys map[string]bool) error {
	rows, err := db.QueryContext(ctx, fmt.Sprintf(
		`SELECT DISTINCT k #>> '{}' FROM %s, jsonb_path_query(%s, 'strict $.**.%s ? (@ <> "")', '{}', true) k WHERE tenant_id = $1`,
		col.Table, col.Name, MetaKey), tenantID)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		keys[key] = true
	}
	return rows.Err()
}

// deleteCopies deletes the keys that are this tenant's signature copies and answers how many went.
func (s *Service) deleteCopies(ctx context.Context, tenantID uuid.UUID, keys map[string]bool) int {
	folder := "/" + tenantID.String() + "/" + objectstore.TypeSignatures + "/"
	deleted := 0
	for key := range keys {
		if !s.store.Owned(key) || !strings.Contains(key, folder) {
			s.log.Warn("tenant purge: not this tenant's signature copy; left alone", zap.String("key", key))
			continue
		}
		if err := s.deleteCopy(ctx, key); err != nil {
			s.log.Error("tenant purge: signature copy not deleted", zap.String("key", key), zap.Error(err))
			continue
		}
		deleted++
	}
	return deleted
}

func (s *Service) deleteCopy(ctx context.Context, key string) error {
	var err error
	for attempt := 0; attempt < purgeAttempts; attempt++ {
		if attempt > 0 {
			t := time.NewTimer(time.Duration(rand.Int64N(int64(purgeBackoff<<(attempt-1))) + 1))
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
		dctx, cancel := context.WithTimeout(ctx, lookupTimeout)
		err = s.store.Delete(dctx, key)
		cancel()
		if err == nil {
			return nil
		}
	}
	return fmt.Errorf("gave up after %d attempts: %w", purgeAttempts, err)
}
