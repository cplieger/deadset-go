package main

import (
	"slices"
	"testing"

	"github.com/cplieger/deadset-spec/v8/report"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// A module below the target's internal directory that does not load may import
// every package Go's internal rule lets it import, so what only it may name is
// not dead at certain: the export of an internal package it may import, the
// unexported declaration that export keeps, the test of that export and the field
// of an unexported type that export returns. A field of an unexported type no such
// export reaches, and the dead export of an internal package whose parent its
// module path does not lie below, are still reported at certain.
func TestAnalyzeHoldsWhatAnUnloadedModuleMayImportThroughTheInternalRule(t *testing.T) {
	t.Parallel()
	base := writeModule(t, map[string]string{
		repositoryDocument: `{"target": {"kind": "library"}}`,
		"go.mod":           "module example.com/lib\n\ngo 1.27.1\n",
		"lib.go": "package lib\n\nimport (\n\t\"example.com/lib/a\"\n\t\"example.com/lib/internal/x\"\n)\n\n" +
			"// Run is the library's API.\nfunc Run() { x.Live(); a.Run() }\n",
		"a/a.go": "package a\n\nimport \"example.com/lib/a/internal/y\"\n\n// Run is what the library calls.\nfunc Run() { y.Live() }\n",
		"internal/x/x.go": "package x\n\n// Live is what the library calls.\nfunc Live() { _ = hidden{} }\n\n" +
			"// Used is what the unloaded module calls.\nfunc Used() int { return helper() }\n\nfunc helper() int { return 1 }\n\n" +
			"type hidden struct{ F int }\n\ntype shown struct{ G int }\n\n// New is what the unloaded module may call.\nfunc New() *shown { return &shown{} }\n",
		"internal/x/x_test.go": "package x\n\nimport \"testing\"\n\nfunc TestUsed(t *testing.T) {\n\tif Used() != 1 {\n\t\tt.Fatal(\"Used\")\n\t}\n}\n",
		"a/internal/y/y.go":    "package y\n\n// Live is what the library calls.\nfunc Live() {}\n\n// Spare is what nothing calls.\nfunc Spare() {}\n",
		"internal/gen/go.mod": "module example.com/lib/internal/gen\n\ngo 1.27.1\n\n" +
			"require (\n\texample.com/lib v0.0.0\n\texample.com/absent v1.0.0\n)\n\nreplace example.com/lib => ../..\n",
		"internal/gen/main.go": "package main\n\nimport (\n\t\"example.com/absent\"\n\t\"example.com/lib/internal/x\"\n)\n\n" +
			"func main() { _ = x.Used(); absent.Run() }\n",
	})

	got := runAnalyze(t, base)
	if got.code != vocab.ExitFindings {
		t.Fatalf("analyze with an unloaded module under internal = %d, want %d; stderr:\n%s", got.code, vocab.ExitFindings, got.stderr)
	}
	envelope := envelopeAt(t, got.reportPath)
	var reported []string
	for _, f := range envelope.Findings {
		reported = append(reported, string(f.Code)+" "+f.Symbol.Ref+" "+string(f.Confidence))
	}
	want := []string{"DS1101 go://example.com/lib/a/internal/y#Spare certain", "DS1003 go://example.com/lib/internal/x#hidden.F certain"}
	if !slices.Equal(reported, want) {
		t.Errorf("analyze with an unloaded module under internal reported %v, want %v", reported, want)
	}
	if !slices.ContainsFunc(envelope.Notes, func(n report.Note) bool {
		return n.Kind == report.NoteKindModuleNotLoaded && n.Path == "internal/gen"
	}) {
		t.Errorf("analyze with an unloaded module under internal noted %+v, want internal/gen not loaded", envelope.Notes)
	}
}
