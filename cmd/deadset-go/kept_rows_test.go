package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// A baseline write whose run withheld findings on an unfinished walk of the
// configured roots keeps each row of the document that records one, where the
// document holds it, and drops a row recording a finding the run neither reported
// nor withheld; another scheme's row is writeBaseline's to keep.
func TestKeptRowsKeepsTheWithheldRowsWhereTheDocumentHoldsThem(t *testing.T) {
	t.Parallel()
	row := func(code vocab.Code, name string) core.Recorded {
		return core.Recorded{Code: code, Symbol: "go://example.com/budget/api#" + name, Path: "api/api.go"}
	}
	use, local, shared, gone, count := row("DS1001", "Use"), row("DS1501", "Local"), row("DS1502", "Shared"), row("DS1001", "Gone"), row("DS1001", "Count")
	dir := sandbox.Dir(t)
	path := filepath.Join(dir, core.BaselineFileName)
	document := `{
  "description": "rows a full run wrote",
  "baseline": [
    {"code": "DS1501", "symbol": "go://example.com/budget/api#Local", "path": "api/api.go", "reason": "recorded"},
    {"code": "DS1001", "symbol": "go://example.com/budget/api#Use", "path": "api/api.go", "reason": "recorded"},
    {"code": "DS1001", "symbol": "go://example.com/budget/api#Gone", "path": "api/api.go", "reason": "recorded"},
    {"code": "DS1502", "symbol": "go://example.com/budget/api#Shared", "path": "api/api.go", "reason": "recorded"},
    {"code": "DS1001", "symbol": "go://example.com/budget/api#Count", "path": "api/api.go", "reason": "recorded"},
    {"code": "DS1501", "symbol": "ts://src/a.ts#A", "path": "src/a.ts", "reason": "recorded"}
  ]
}
`
	if err := sandbox.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatalf("Setup: %v", err)
	}

	got := keptRows(path, []core.Recorded{use, count}, []core.Recorded{local, shared})
	if want := []core.Recorded{local, use, shared, count}; !slices.Equal(got, want) {
		t.Errorf("keptRows() = %v, want %v: the withheld rows where the document holds them, %v dropped", got, want, gone)
	}
	if got := keptRows(path, []core.Recorded{use}, nil); !slices.Equal(got, []core.Recorded{use}) {
		t.Errorf("keptRows() with nothing withheld = %v, want the recorded rows alone", got)
	}
}
