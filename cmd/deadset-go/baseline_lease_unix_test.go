//go:build unix

package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/go/filesafe"
)

// A baseline write waits for the lease another writer holds on the lock file
// beside the document, so the read of the rows it keeps and the replacement are one
// step: under a held lease the write does not start, and it completes once the
// lease is released.
func TestABaselineWriteWaitsForTheLeaseAnotherWriterHolds(t *testing.T) {
	t.Parallel()
	path := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
	held, err := filesafe.AcquireLease(t.Context(), path+baselineLockSuffix)
	if err != nil {
		t.Fatalf("Setup: AcquireLease: %v", err)
	}
	provenance := core.Provenance{Analyzer: "deadset-go", Version: "1.0.0"}

	waiting, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := writeBaseline(waiting, path, nil, provenance); err == nil {
		t.Errorf("writeBaseline under another writer's lease = nil, want it to wait until its context ends")
	}
	if err := held.Close(); err != nil {
		t.Fatalf("Setup: release the lease: %v", err)
	}
	if err := writeBaseline(t.Context(), path, nil, provenance); err != nil {
		t.Errorf("writeBaseline once the lease is released = %v, want the document written", err)
	}
}
