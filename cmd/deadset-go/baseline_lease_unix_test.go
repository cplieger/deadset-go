//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/go/filesafe"
)

// The lock file of a baseline is under the user cache directory, never beside the
// baseline, so no checkout writes it; two spellings of one document through a
// symbolic link name one lock.
func theBaselineLockIsOutsideTheTargetAndOnePerDocument(t *testing.T, cache string) {
	dir := sandbox.Dir(t)
	if err := sandbox.Symlink(dir, filepath.Join(sandbox.Dir(t), "link")); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	direct, err := baselineLockPath(filepath.Join(dir, core.BaselineFileName))
	if err != nil {
		t.Fatalf("baselineLockPath = %v", err)
	}
	if !strings.HasPrefix(direct, filepath.Join(cache, "deadset", "baseline-locks")+string(filepath.Separator)) {
		t.Errorf("baselineLockPath = %s, want it under %s/deadset/baseline-locks", direct, cache)
	}
	if strings.HasPrefix(direct, dir) {
		t.Errorf("baselineLockPath = %s, want it outside the baseline's directory %s", direct, dir)
	}
	linked, err := baselineLockPath(filepath.Join(filepath.Dir(dir), "..", filepath.Base(filepath.Dir(dir)), filepath.Base(dir), core.BaselineFileName))
	if err != nil || linked != direct {
		t.Errorf("baselineLockPath of another spelling of one document = %s, %v, want %s", linked, err, direct)
	}
}

// A baseline write waits for the lease another writer holds, so the read of the
// rows it keeps and the replacement are one step: under a held lease the write does
// not start, and it completes once the lease is released.
func aBaselineWriteWaitsForTheLeaseAnotherWriterHolds(t *testing.T) {
	path := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
	lock, err := baselineLockPath(path)
	if err != nil {
		t.Fatalf("Setup: baselineLockPath = %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	held, err := filesafe.AcquireLease(t.Context(), lock)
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
	if _, err := os.Stat(path + ".lock"); err == nil {
		t.Errorf("the write left %s.lock beside the baseline, want no file beside it", path)
	}
}

// A lock file this user cannot hold safely, one other users may write, is refused
// with a message naming the lock file and the fix.
func aBaselineWriteNamesALockFileItRefuses(t *testing.T) {
	path := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
	lock, err := baselineLockPath(path)
	if err != nil {
		t.Fatalf("Setup: baselineLockPath = %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(lock), 0o700); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if err := os.Chmod(lock, 0o644); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	err = writeBaseline(t.Context(), path, nil, core.Provenance{Analyzer: "deadset-go", Version: "1.0.0"})
	if err == nil || !strings.Contains(err.Error(), lock) || !strings.Contains(err.Error(), "delete it") {
		t.Errorf("writeBaseline over a lock file at mode 0644 = %v, want a refusal naming %s and the fix", err, lock)
	}
}

// TestTheBaselineLease runs the lease's cases under one user cache directory of the
// test's own, which it names through XDG_CACHE_HOME for the process.
func TestTheBaselineLease(t *testing.T) {
	cache := sandbox.Dir(t)
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Run("the_lock_is_outside_the_target_and_one_per_document", func(t *testing.T) {
		theBaselineLockIsOutsideTheTargetAndOnePerDocument(t, cache)
	})
	t.Run("a_write_waits_for_the_lease_another_writer_holds", aBaselineWriteWaitsForTheLeaseAnotherWriterHolds)
	t.Run("a_write_names_a_lock_file_it_refuses", aBaselineWriteNamesALockFileItRefuses)
}
