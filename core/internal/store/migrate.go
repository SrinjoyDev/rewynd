package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"time"
)

// Schema versions live in PRAGMA user_version; schema.go is version 0, the shape v0.2.1 wrote.
// Each migration is forward-only and purely additive, so an older core keeps working on a
// database a newer one upgraded.
var migrations = []func(*sql.Tx) error{
	migrate1, // version 1: the recording order, the database identity and the service index
	migrate2, // version 2: one exception per request, type and message
}

// afterMigration, when set by a test, is told each schema version this process applied.
var afterMigration func(version int)

// migrate brings the database to the newest version. It takes the write lock with BEGIN
// IMMEDIATE and re-reads user_version under it, so when several processes open one database at
// the same moment, exactly one applies each migration and the others find it done.
func migrate(db *sql.DB) error {
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return fmt.Errorf("schema version: %w", err)
	}
	if v >= len(migrations) {
		return nil
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer tx.Rollback()
	if err := tx.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return fmt.Errorf("schema version: %w", err)
	}
	if v >= len(migrations) {
		return nil
	}
	from := v
	for ; v < len(migrations); v++ {
		if err := migrations[v](tx); err != nil {
			return fmt.Errorf("migration %d: %w", v+1, err)
		}
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", v)); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	if afterMigration != nil {
		for n := from + 1; n <= v; n++ {
			afterMigration(n)
		}
	}
	return nil
}

// SchemaVersion is the database's schema version, its PRAGMA user_version: the newest this binary
// knows once Open has migrated it, or a later one a newer core wrote.
func (s *Store) SchemaVersion() (int, error) {
	var v int
	err := s.db.QueryRow("PRAGMA user_version").Scan(&v)
	return v, err
}

// migrate1 is Technical Design §7.2. Every statement is idempotent (IF NOT EXISTS, INSERT OR
// IGNORE, a duplicate column tolerated), so the migration also finishes one a crash interrupted.
// Filling request_services for existing requests is not part of it: the daemon's Backfill does
// that afterwards, in short transactions.
func migrate1(tx *sql.Tx) error {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return err
	}
	// meta holds the database's identity (part of every cursor), the recording order
	// (monotonic, never reset), the number of clears and the time of the newest one.
	if _, err := tx.Exec("CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value)"); err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO meta (key, value) VALUES
		('db_id', ?), ('ingest_seq', 0), ('clear_epoch', 0), ('last_clear_at', NULL)`, hex.EncodeToString(id[:])); err != nil {
		return err
	}
	// NULL on rows an older core recorded: they sort below every cursor, so they are never new.
	for _, col := range []string{"recorded_seq INTEGER", "recorded_at INTEGER", "updated_seq INTEGER"} {
		if _, err := tx.Exec("ALTER TABLE requests ADD COLUMN " + col); err != nil && !isDuplicateColumn(err) {
			return err
		}
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS request_services (
		   request_id TEXT NOT NULL,
		   service    TEXT NOT NULL,
		   PRIMARY KEY (request_id, service)
		 ) WITHOUT ROWID`,
		"CREATE INDEX IF NOT EXISTS idx_request_services_service ON request_services(service, request_id)",
		"CREATE INDEX IF NOT EXISTS idx_requests_updated_seq ON requests(updated_seq)",
		"CREATE INDEX IF NOT EXISTS idx_requests_recorded_seq ON requests(recorded_seq)",
		"CREATE INDEX IF NOT EXISTS idx_requests_started_id ON requests(started_at DESC, id DESC)",
		"CREATE INDEX IF NOT EXISTS idx_spans_nplus1 ON spans(type, request_id, db_statement_norm)",
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// migrate2 lets WriteBatch's one-exception-per-request rule (insertExceptionOnce, REQ-152) find a
// match through an index. With idx_exceptions_request alone, it read every exception the request
// already had: one job recording 20,000 distinct exceptions took 87 s, and a batch of 100 held
// the write lock for 772 ms. With this index, the same job took 0.5 s. The rule never looks up a
// row with no request id, so the index leaves those out: at a 50,000-request buffer with the
// 500,000 such rows retention allows, building it on upgrade takes 0.29 s instead of 1.75 s.
func migrate2(tx *sql.Tx) error {
	_, err := tx.Exec("CREATE INDEX IF NOT EXISTS idx_exceptions_once ON exceptions(request_id, type, message) WHERE request_id <> ''")
	return err
}

const (
	backfillBatch = 2000                  // requests per backfill transaction
	backfillPause = 50 * time.Millisecond // between batches, so ingest is never starved
)

// afterBackfillBatch, when set by a test, is told the size of each committed backfill batch.
var afterBackfillBatch func(n int)

// Backfill fills request_services for requests that have no row in it: those recorded before
// the table existed, or by an older core after a downgrade. Each request gets its entry service
// (empty when it has none, so every request ends with a row) and the services its spans ran in,
// 2,000 requests per transaction with a 50 ms pause between. "No row yet" is the progress
// marker, so a backfill stopped by a restart resumes where it was. Only the daemon runs it.
func (s *Store) Backfill(ctx context.Context) error {
	var after int64 // the last rowid this run handled; earlier rows were done or already had rows
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, last, err := s.backfillOnce(after)
		if err != nil {
			return fmt.Errorf("backfill request services: %w", err)
		}
		if n == 0 {
			return nil
		}
		after = last
		if afterBackfillBatch != nil {
			afterBackfillBatch(n)
		}
		t := time.NewTimer(backfillPause)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// backfillOnce handles the next batch of requests without rows. It reads outside the write
// lock and holds it only for the inserts, which skip any request pruned in between; spans that
// arrive meanwhile get their rows from WriteBatch itself.
func (s *Store) backfillOnce(after int64) (n int, last int64, err error) {
	rows, err := s.db.Query(`SELECT rowid, id, COALESCE(service,'') FROM requests
		WHERE rowid > ? AND NOT EXISTS (SELECT 1 FROM request_services rs WHERE rs.request_id = requests.id)
		ORDER BY rowid LIMIT ?`, after, backfillBatch)
	if err != nil {
		return 0, 0, err
	}
	var add []serviceRow
	var ids []string
	for rows.Next() {
		var r serviceRow
		if err := rows.Scan(&last, &r.requestID, &r.service); err != nil {
			rows.Close()
			return 0, 0, err
		}
		add = append(add, r)
		ids = append(ids, r.requestID)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return 0, 0, err
	}
	for _, part := range chunk(ids, idsPerStatement) {
		in, args := inClause(part)
		spanRows, err := s.db.Query(`SELECT DISTINCT request_id, json_extract(attrs_json, '$."service.name"') svc
			FROM spans WHERE request_id IN `+in+` AND svc IS NOT NULL AND svc != ''`, args...)
		if err != nil {
			return 0, 0, err
		}
		for spanRows.Next() {
			var r serviceRow
			if err := spanRows.Scan(&r.requestID, &r.service); err != nil {
				spanRows.Close()
				return 0, 0, err
			}
			add = append(add, r)
		}
		spanRows.Close()
		if err := spanRows.Err(); err != nil {
			return 0, 0, err
		}
	}

	s.wmu.Lock()
	defer s.wmu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	if err := insertServices(tx, add, true); err != nil {
		return 0, 0, err
	}
	return len(ids), last, tx.Commit()
}
