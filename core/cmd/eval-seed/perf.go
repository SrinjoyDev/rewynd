package main

import (
	"context"
	"fmt"
	"os"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"

	"github.com/SrinjoyDev/rewynd/core/internal/config"
	"github.com/SrinjoyDev/rewynd/core/internal/perftest"
)

// The perf fixtures (-fixtures perf -requests 1000|50000) are NFR-010's two buffers of D-14's
// average request, defined once in core/internal/perftest: 20 spans (10 of them identical
// queries) and 5 logs each, at fixed ids and timestamps, the same requests the server performance
// tests write. They are recorded through OTLP/gRPC, 500 requests to an export, traces then logs.

// perfSizes are the -requests the perf fixtures take.
var perfSizes = perftest.Sizes

// seedPerf records requests 0 to n-1 through conn and returns the first export error.
func seedPerf(conn *grpc.ClientConn, n int) error {
	traces := coltracepb.NewTraceServiceClient(conn)
	logs := collogspb.NewLogsServiceClient(conn)
	for from := 0; from < n; from += perftest.BatchSize {
		t, l := perftest.Export(from, min(from+perftest.BatchSize, n))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		_, err := traces.Export(ctx, t)
		if err == nil {
			_, err = logs.Export(ctx, l)
		}
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// databaseSize is the size of the database the core records into, as config resolves it from
// REWYND_DB and REWYND_HOME, with its write-ahead log, for the release notes (NFR-010, Technical
// Design §10.2). It is read once the last export is answered, that is, committed.
func databaseSize() (string, error) {
	path := config.DBPath()
	db, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("the database at %s: %w (run eval-seed with the core's REWYND_HOME or REWYND_DB)", path, err)
	}
	var wal int64
	if fi, err := os.Stat(path + "-wal"); err == nil {
		wal = fi.Size()
	}
	total := db.Size() + wal
	return fmt.Sprintf("database %s: %d bytes and %d bytes of write-ahead log, %d bytes (%.1f MiB) in all", path, db.Size(), wal, total, float64(total)/(1<<20)), nil
}
