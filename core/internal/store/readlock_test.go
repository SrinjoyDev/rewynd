package store

import (
	"testing"
	"time"
)

// TestDashboardReadsNeverTakeTheWriteMutex is AC-10 (NFR-011): with Store.wmu held, as during
// a long WriteBatch or Prune, and another process holding SQLite's write lock, every read the
// dashboard and the agent loop use still completes, so a slow read can never stall ingest and
// ingest can never stall a read.
func TestDashboardReadsNeverTakeTheWriteMutex(t *testing.T) {
	st := newTestStore(t)
	if err := st.WriteBatch(threeTraces()); err != nil {
		t.Fatal(err)
	}
	other, err := Open(st.path(t))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	writer, err := other.db.Begin() // BEGIN IMMEDIATE: holds the database's write lock
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()

	st.wmu.Lock()
	defer st.wmu.Unlock()
	reads := map[string]func() error{
		"Head":     func() error { _, err := st.Head(); return err },
		"ListPage": func() error { _, _, err := st.ListPage(PageOptions{}); return err },
		"ListPage service": func() error {
			_, _, err := st.ListPage(PageOptions{ListOptions{InvolvesServices: []string{"billing"}, Search: "che"}})
			return err
		},
		"ListPage delta": func() error { _, _, err := st.ListPage(PageOptions{ListOptions{ChangedSince: 1}}); return err },
		"Services":       func() error { _, err := st.Services(); return err },
		"Resolve":        func() error { _, err := st.Resolve("cccc", 20); return err },
		"UpdatedSeq":     func() error { _, err := st.UpdatedSeq("cccc0000000000000000000000000003"); return err },
		"LastClearAt":    func() error { _, err := st.LastClearAt(); return err },
		"ListRequests":   func() error { _, err := st.ListRequests(ListOptions{RecordedAfterSeq: 0}); return err },
		"GetRequest":     func() error { _, err := st.GetRequest("cccc"); return err },
		"Count":          func() error { _, err := st.Count(); return err },
	}
	for name, read := range reads {
		done := make(chan error, 1)
		go func() { done <- read() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s blocked behind the write mutex or the write lock", name)
		}
	}
}
