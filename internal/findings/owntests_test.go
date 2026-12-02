package findings

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// linuxAndWindows is the matrix of two configurations the own-tests fixtures split
// their files over.
func linuxAndWindows() []load.Configuration {
	return []load.Configuration{
		{ID: "linux-amd64", OS: "linux", Arch: "amd64"},
		{ID: "windows-amd64", OS: "windows", Arch: "amd64"},
	}
}

// A declaration of an application's package that only the package's own tests use
// is a test-only use at the class reachability gives it, and the cap stays wherever
// another test, a load that did not read everything, or an open consumer set may
// use the package: a test of another package one configuration compiles, a nested
// module that may import the package's internal tree, a nested module the load
// dropped, and a library target.
func TestATestOnlyUseOfAPackageOnlyItsOwnTestsUseKeepsItsClass(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, archive  string
		library        bool
		configurations []load.Configuration
		want           vocab.Class
	}{
		{name: "own tests", archive: "declarations-own-tests-internal.txtar", want: vocab.Certain},
		{name: "foreign test in one configuration", archive: "declarations-own-tests-matrix-foreign.txtar", configurations: linuxAndWindows(), want: vocab.Possible},
		{name: "foreign test in one configuration reversed", archive: "declarations-own-tests-matrix-foreign.txtar", configurations: []load.Configuration{linuxAndWindows()[1], linuxAndWindows()[0]}, want: vocab.Possible},
		{name: "configuration excluding the package", archive: "declarations-own-tests-matrix-excluded.txtar", configurations: linuxAndWindows(), want: vocab.Certain},
		{name: "nested module under the internal tree's parent", archive: "declarations-own-tests-nested-importable.txtar", want: vocab.Possible},
		{name: "nested module elsewhere", archive: "declarations-own-tests-nested-apart.txtar", want: vocab.Certain},
		{name: "dropped nested module", archive: "declarations-own-tests-nested-dropped.txtar", want: vocab.Possible},
		{name: "library", archive: "declarations-own-tests-internal.txtar", library: true, want: vocab.Possible},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			if test.library {
				resolved = libraryConfig()
			}
			resolved.Analysis.MinConfidence = vocab.Possible
			result := computed(t, inputOf(t, test.archive, resolved, Consumers{}, test.configurations...), declarationEmitters())

			found := findingOf(t, result.Findings, vocab.TestOnlyUse, "Fetch")
			if found.Class != test.want || found.Confidence != test.want {
				t.Errorf("%s Fetch over %s has class %s and confidence %s, want %s",
					vocab.TestOnlyUse, test.archive, found.Class, found.Confidence, test.want)
			}
		})
	}
}

// A production caller under one configuration makes its callee live, whatever the
// own test every configuration compiles says.
func TestAPackageOneConfigurationCallsFromProductionHasNoTestOnlyUse(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	resolved.Analysis.MinConfidence = vocab.Possible
	result := computed(t, inputOf(t, "declarations-own-tests-matrix-production.txtar", resolved, Consumers{}, linuxAndWindows()...), declarationEmitters())

	if got := namesUnder(result.Findings, vocab.TestOnlyUse); len(got) != 0 {
		t.Errorf("the pass reports %s about %v, want nothing: linux calls Fetch from production", vocab.TestOnlyUse, got)
	}
}

// A consumer's test file is no own test of the target's package, so a declaration
// it uses keeps the cap.
func TestATestOnlyUseAConsumersTestSharesKeepsTheCap(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "declarations-own-tests-consumer-test.txtar"))
	if err != nil {
		t.Fatalf("Setup: read declarations-own-tests-consumer-test.txtar: %v", err)
	}
	resolved := applicationConfig()
	resolved.Analysis.MinConfidence = vocab.Possible
	result := computed(t, sectionsInput(t, "declarations-own-tests-consumer-test.txtar", data, resolved), declarationEmitters())

	found := findingOf(t, result.Findings, vocab.TestOnlyUse, "Fetch")
	if found.Class != vocab.Possible || found.Confidence != vocab.Possible {
		t.Errorf("%s Fetch has class %s and confidence %s, want possible", vocab.TestOnlyUse, found.Class, found.Confidence)
	}
}

// A write-only field of a package only its own tests use keeps the cap, while the
// package's test-only use keeps its class.
func TestAWriteOnlyFieldOfAPackageOnlyItsOwnTestsUseKeepsTheCap(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	resolved.Analysis.MinConfidence = vocab.Possible
	emitters := declarationEmitters()
	emitters[vocab.WriteOnlySymbol] = writeOnlySymbol
	result := computed(t, inputOf(t, "declarations-own-tests-field-read-by-tests.txtar", resolved, Consumers{}), emitters)

	for _, want := range []struct {
		code  vocab.Code
		name  string
		class vocab.Class
	}{
		{vocab.WriteOnlySymbol, "Volume.Initialized", vocab.Possible},
		{vocab.TestOnlyUse, "NewVolume", vocab.Certain},
	} {
		found := findingOf(t, result.Findings, want.code, want.name)
		if found.Class != want.class || found.Confidence != want.class {
			t.Errorf("%s %s has class %s and confidence %s, want %s",
				want.code, want.name, found.Class, found.Confidence, want.class)
		}
	}
}
