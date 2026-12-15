package store

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// migrateHelperDB makes this test binary one process opening a database: it says "ready",
// waits for the test to release every helper at once, opens the store and reports how many
// migrations it applied itself.
const migrateHelperDB = "REWYND_TEST_MIGRATE_DB"

func init() {
	path := os.Getenv(migrateHelperDB)
	if path == "" {
		return
	}
	applied := 0
	afterMigration = func(int) { applied++ }
	fmt.Println("ready")
	if _, err := bufio.NewReader(os.Stdin).ReadString('\n'); err != nil {
		fmt.Fprintln(os.Stderr, "barrier:", err)
		os.Exit(2)
	}
	st, err := Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		os.Exit(1)
	}
	st.Close()
	fmt.Printf("applied %d\n", applied)
	os.Exit(0)
}

// assertSchemaV1 checks what AC-4 lists: the four meta rows, the three sequence columns,
// request_services WITHOUT ROWID with its index, and the four indexes; and, since migration 2
// (REWYND-047), user_version 2 and idx_exceptions_once.
func assertSchemaV1(t *testing.T, path string) {
	t.Helper()
	db := rawDB(t, path)
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil || v != 2 {
		t.Fatalf("user_version = %d (%v), want 2", v, err)
	}
	meta := map[string]any{}
	rows, err := db.Query("SELECT key, value FROM meta")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		var val any
		if err := rows.Scan(&k, &val); err != nil {
			t.Fatal(err)
		}
		meta[k] = val
	}
	rows.Close()
	if len(meta) != 4 || meta["ingest_seq"] != int64(0) || meta["clear_epoch"] != int64(0) || meta["last_clear_at"] != nil {
		t.Fatalf("meta rows = %v, want db_id, ingest_seq 0, clear_epoch 0, last_clear_at NULL", meta)
	}
	if id, _ := meta["db_id"].(string); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(id) {
		t.Fatalf("db_id = %v, want 16 hex characters", meta["db_id"])
	}
	cols := map[string]string{}
	rows, err = db.Query("SELECT name, type FROM pragma_table_info('requests')")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n, typ string
		rows.Scan(&n, &typ)
		cols[n] = typ
	}
	rows.Close()
	for _, c := range []string{"recorded_seq", "recorded_at", "updated_seq"} {
		if cols[c] != "INTEGER" {
			t.Errorf("requests.%s is %q, want an INTEGER column", c, cols[c])
		}
	}
	var ddl string
	if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE name='request_services'").Scan(&ddl); err != nil {
		t.Fatalf("request_services: %v", err)
	}
	if !strings.Contains(ddl, "WITHOUT ROWID") || !strings.Contains(ddl, "PRIMARY KEY (request_id, service)") {
		t.Errorf("request_services is %q, want PRIMARY KEY (request_id, service) WITHOUT ROWID", ddl)
	}
	for name, want := range map[string]string{
		"idx_request_services_service": "request_services(service, request_id)",
		"idx_requests_updated_seq":     "requests(updated_seq)",
		"idx_requests_recorded_seq":    "requests(recorded_seq)",
		"idx_requests_started_id":      "requests(started_at DESC, id DESC)",
		"idx_spans_nplus1":             "spans(type, request_id, db_statement_norm)",
		"idx_exceptions_once":          "exceptions(request_id, type, message) WHERE request_id <> ''",
	} {
		var sql string
		if err := db.QueryRow("SELECT sql FROM sqlite_master WHERE type='index' AND name=?", name).Scan(&sql); err != nil {
			t.Errorf("index %s: %v", name, err)
		} else if !strings.HasSuffix(sql, want) {
			t.Errorf("index %s is %q, want ON %s", name, sql, want)
		}
	}
}

// TestOpenMigratesV021Database is AC-4: a v0.2.1 database is upgraded in place and its rows are
// kept, with NULL sequence columns, so they are never new to a cursor.
func TestOpenMigratesV021Database(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	writeV021DB(t, path, 30)
	applied := 0
	afterMigration = func(int) { applied++ }
	t.Cleanup(func() { afterMigration = nil })

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if applied != 2 {
		t.Fatalf("applied %d migrations, want 2", applied)
	}
	assertSchemaV1(t, path)
	reqs, err := st.ListRequests(ListOptions{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 30 || reqs[0].Counts.Logs != 1 || reqs[0].Counts.Exceptions != 1 {
		t.Fatalf("after migration listed %d requests (first %+v), want the 30 v0.2.1 rows with their logs and exceptions", len(reqs), reqs[0].Counts)
	}
	var stamped int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM requests WHERE recorded_seq IS NOT NULL OR recorded_at IS NOT NULL OR updated_seq IS NOT NULL").Scan(&stamped); err != nil || stamped != 0 {
		t.Fatalf("%d v0.2.1 rows got sequence values (%v), want 0", stamped, err)
	}
}

// TestReopenChangesNothing is AC-4: opening a migrated database again applies nothing and
// leaves the schema, the meta rows (db_id included) and the version exactly as they were.
func TestReopenChangesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	writeV021DB(t, path, 3)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	before := schemaState(t, rawDB(t, path))

	applied := 0
	afterMigration = func(int) { applied++ }
	t.Cleanup(func() { afterMigration = nil })
	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		st.Close()
	}
	if applied != 0 {
		t.Fatalf("reopening applied %d migrations, want 0", applied)
	}
	if after := schemaState(t, rawDB(t, path)); after != before {
		t.Fatalf("reopening changed the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestNewDatabaseGetsSchemaV1 shows a fresh file takes the same path as an upgrade.
func TestNewDatabaseGetsSchemaV1(t *testing.T) {
	st := newTestStore(t)
	assertSchemaV1(t, st.path(t))
}

// TestConcurrentOpenMigratesOnce is AC-4: two processes released at the same moment open one
// v0.2.1 database; exactly one applies the migrations and the other finds them applied.
func TestConcurrentOpenMigratesOnce(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 5; round++ {
		path := filepath.Join(t.TempDir(), "rewynd.sqlite")
		writeV021DB(t, path, 200)

		type helper struct {
			cmd   *exec.Cmd
			stdin interface{ Write([]byte) (int, error) }
			out   *bufio.Scanner
		}
		var helpers []helper
		for i := 0; i < 2; i++ {
			cmd := exec.Command(exe, "-test.run=^$")
			cmd.Env = append(os.Environ(), migrateHelperDB+"="+path)
			cmd.Stderr = os.Stderr
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			h := helper{cmd, in, bufio.NewScanner(out)}
			if !h.out.Scan() || h.out.Text() != "ready" {
				t.Fatalf("helper %d did not get ready: %q", i, h.out.Text())
			}
			helpers = append(helpers, h)
		}
		for _, h := range helpers { // release both at once
			h.stdin.Write([]byte("go\n"))
		}
		total := 0
		for i, h := range helpers {
			if !h.out.Scan() {
				t.Fatalf("round %d helper %d: no report", round, i)
			}
			var n int
			if _, err := fmt.Sscanf(h.out.Text(), "applied %d", &n); err != nil {
				t.Fatalf("round %d helper %d said %q", round, i, h.out.Text())
			}
			total += n
			if err := h.cmd.Wait(); err != nil {
				t.Fatalf("round %d helper %d: %v", round, i, err)
			}
		}
		if total != 2 {
			t.Fatalf("round %d: two concurrent openers applied %d migrations, want migrations 1 and 2 exactly once", round, total)
		}
		assertSchemaV1(t, path)
	}
}

// TestInterruptedMigrationIsFinished is the hygiene rule: every migration statement is
// idempotent, so a database a crash left half-way through (or a half-applied script) is
// finished by the next open.
func TestInterruptedMigrationIsFinished(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rewynd.sqlite")
	writeV021DB(t, path, 5)
	db := rawDB(t, path)
	for _, q := range []string{
		"CREATE TABLE meta (key TEXT PRIMARY KEY, value)",
		"INSERT INTO meta VALUES ('db_id', '00112233aabbccdd')",
		"ALTER TABLE requests ADD COLUMN recorded_seq INTEGER",
		"CREATE INDEX idx_requests_recorded_seq ON requests(recorded_seq)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("open a half-migrated database: %v", err)
	}
	defer st.Close()
	assertSchemaV1(t, path)
	if h, err := st.Head(); err != nil || h.DBID != "00112233aabbccdd" {
		t.Fatalf("db_id = %q (%v), want the one already stored", h.DBID, err)
	}
}
