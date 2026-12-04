package findings

import (
	"testing"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

// theOtherConsumer is the second consumer identifier the ceiling cases name.
const theOtherConsumer = "example.com/other"

func TestThePublishedCeilingIsWhatTheDeclaredConsumerSetSupports(t *testing.T) {
	t.Parallel()
	for name, one := range map[string]struct {
		consumers Consumers
		want      vocab.Class
	}{
		"an open set whose consumer loaded": {
			consumers: Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}},
			want:      vocab.Possible,
		},
		"an open set declaring no consumer": {
			consumers: Consumers{},
			want:      vocab.Possible,
		},
		"a complete set declaring no consumer": {
			consumers: Consumers{Complete: true},
			want:      vocab.Possible,
		},
		"a complete set whose every consumer loaded": {
			consumers: Consumers{Declared: []string{theConsumer, theOtherConsumer}, Loaded: []string{theConsumer, theOtherConsumer}, Complete: true},
			want:      vocab.Certain,
		},
		"a complete set where exactly one distinct consumer did not load": {
			consumers: Consumers{Declared: []string{theConsumer, theOtherConsumer}, Loaded: []string{theConsumer}, Complete: true},
			want:      vocab.Probable,
		},
		"a complete set where two consumers did not load": {
			consumers: Consumers{Declared: []string{theConsumer, theOtherConsumer}, Complete: true},
			want:      vocab.Possible,
		},
		"a complete set where one consumer loaded under an id nobody declared": {
			consumers: Consumers{Declared: []string{theConsumer, theOtherConsumer}, Loaded: []string{"example.com/unknown"}, Complete: true},
			want:      vocab.Possible,
		},
		"a complete set declaring one consumer twice that loaded once": {
			consumers: Consumers{Declared: []string{theConsumer, theConsumer}, Loaded: []string{theConsumer}, Complete: true},
			want:      vocab.Certain,
		},
		"a complete set declaring one failed consumer twice beside a loaded one": {
			consumers: Consumers{Declared: []string{theOtherConsumer, theConsumer, theOtherConsumer}, Loaded: []string{theConsumer}, Complete: true},
			want:      vocab.Probable,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := &pass{Input: &Input{Consumers: one.consumers}}
			if got := in.publishedCeiling(); got != one.want {
				t.Errorf("publishedCeiling() over %+v = %q, want %q", one.consumers, got, one.want)
			}
		})
	}
}

func TestTheCeilingLowersOnlyTheUnusedExportFindingOfAnOpenSet(t *testing.T) {
	t.Parallel()
	for name, one := range map[string]struct {
		consumers Consumers
		want      vocab.Class
	}{
		"an open set whose consumer loaded": {
			consumers: Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}},
			want:      vocab.Possible,
		},
		"a complete set whose consumer loaded": {
			consumers: Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}, Complete: true},
			want:      vocab.Certain,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resolved := libraryConfig()
			resolved.Consumers.Complete = one.consumers.Complete
			resolved.Analysis.MinConfidence = vocab.Possible
			in := inputOf(t, "published-ceiling.txtar", resolved, one.consumers)

			result := computed(t, in, declarationEmitters())

			export := findingOf(t, result.Findings, vocab.UnusedExported, "Resume")
			if export.Class != vocab.Certain {
				t.Errorf("the pass reports the class %q for Resume, want certain: the ceiling moves no class", export.Class)
			}
			if export.Confidence != one.want {
				t.Errorf("the pass reports Resume at %q, want %q", export.Confidence, one.want)
			}
			member := findingOf(t, result.Findings, vocab.UnusedMember, "Options.Stale")
			if member.Confidence != vocab.Certain {
				t.Errorf("the pass reports Options.Stale at %q, want certain: the ceiling caps the unused-export kind only", member.Confidence)
			}
		})
	}
}

func TestTheMinimumWithholdsACappedRootWithItsComponent(t *testing.T) {
	t.Parallel()
	resolved := libraryConfig()
	resolved.Analysis.MinConfidence = vocab.Probable
	consumers := Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}}
	in := inputOf(t, "published-ceiling-component.txtar", resolved, consumers)

	result := computed(t, in, declarationEmitters())

	for _, name := range []string{"(*conf).Kept", "conf.kept"} {
		for i := range result.Findings {
			if result.Findings[i].Symbol.Name == name {
				t.Errorf("the pass reports %s %s at the default minimum, want it withheld with the capped root's component", result.Findings[i].Code, name)
			}
		}
	}
	kept := findingOf(t, result.Withheld, vocab.UnusedMember, "conf.kept")
	export := findingOf(t, result.Withheld, vocab.UnusedExported, "(*conf).Kept")
	if kept.Component.ID != export.Component.ID || !export.Component.Root {
		t.Errorf("conf.kept is in component %q and (*conf).Kept in %q root=%v, want the field to fall with the root", kept.Component.ID, export.Component.ID, export.Component.Root)
	}
	findingOf(t, result.Findings, vocab.UnusedMember, "conf.unread")
}
