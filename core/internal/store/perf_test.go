//go:build perf

package store

import "github.com/SrinjoyDev/rewynd/core/internal/perftest"

// This binary measures alone on the machine (perftest.HoldMachine): the prune and soak checks
// must not run while core/internal/ui's TestPerf measures, nor it while they do.
func init() { perftest.HoldMachine() }
