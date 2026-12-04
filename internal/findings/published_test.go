package findings

import (
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/config"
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

// reportedConfidences is each finding as its code, its name and its confidence.
func reportedConfidences(findings []Finding) map[string]vocab.Class {
	held := make(map[string]vocab.Class, len(findings))
	for i := range findings {
		held[string(findings[i].Code)+" "+findings[i].Symbol.Name] = findings[i].Confidence
	}
	return held
}

// A capped unused export that is no root of its dead component lowers the whole
// component through the component cap, and the held component beneath it with it,
// so every minimum withholds or reports the component whole.
func TestACappedExportThatIsNoRootLowersItsWholeComponent(t *testing.T) {
	t.Parallel()
	peers := []string{"DS1001 (*conf).Kept", "DS1002 spare", "DS1003 conf.kept", "DS1002 slot"}
	for _, minimum := range []vocab.Class{vocab.Possible, vocab.Probable, vocab.Certain} {
		t.Run(string(minimum), func(t *testing.T) {
			t.Parallel()
			resolved := libraryConfig()
			resolved.Analysis.MinConfidence = minimum
			consumers := Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}}
			result := computed(t, inputOf(t, "published-ceiling-peer.txtar", resolved, consumers), declarationEmitters())

			reported, withheld := reportedConfidences(result.Findings), reportedConfidences(result.Withheld)
			for _, peer := range peers {
				if minimum == vocab.Possible {
					if got, held := reported[peer]; !held || got != vocab.Possible {
						t.Errorf("at possible the pass reports %s at %q (reported %v), want possible", peer, got, held)
					}
					continue
				}
				if got, held := reported[peer]; held {
					t.Errorf("at %s the pass reports %s at %q, want it withheld with its component", minimum, peer, got)
				}
				if got := withheld[peer]; got != vocab.Possible {
					t.Errorf("at %s the pass withholds %s at %q, want possible", minimum, peer, got)
				}
			}
			if got := reported["DS1003 conf.unread"]; got != vocab.Certain {
				t.Errorf("the pass reports conf.unread at %q, want certain: it is no member of the capped component", got)
			}
			if minimum == vocab.Possible {
				slot := findingOf(t, result.Findings, vocab.UnusedUnexported, "slot")
				kept := findingOf(t, result.Findings, vocab.UnusedExported, "(*conf).Kept")
				if slot.Component.ID == kept.Component.ID {
					t.Errorf("slot is in Kept's component %q, want the held component of its own", kept.Component.ID)
				}
			}
		})
	}
}

// A dead component holding an endpoint of a declared cross-language edge keeps the
// confidence it has without the published-API ceiling, so the pending finding and
// every member the merge resolves with it read as they did before the ceiling.
func TestTheCeilingLeavesADeadComponentHoldingAnEdgeEndpoint(t *testing.T) {
	t.Parallel()
	for _, minimum := range []vocab.Class{vocab.Possible, vocab.Probable} {
		t.Run(string(minimum), func(t *testing.T) {
			t.Parallel()
			resolved := libraryConfig()
			resolved.Analysis.MinConfidence = minimum
			in := edged(t, "published-ceiling-edge.txtar", resolved)
			in.Consumers = Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}}
			result := computed(t, in, declarationEmitters())

			var pending *Finding
			for i := range result.Evaluations {
				if result.Evaluations[i].Finding != nil {
					pending = result.Evaluations[i].Finding
				}
			}
			if pending == nil || pending.Code != vocab.UnusedExported || pending.Confidence != vocab.Certain {
				t.Fatalf("the edge evaluations carry %+v, want the pending DS1001 about Kept at certain", asNamed(result.Evaluations))
			}
			reported := reportedConfidences(result.Findings)
			for _, peer := range []string{"DS1002 spare", "DS1003 conf.kept", "DS1002 slot"} {
				if got := reported[peer]; got != vocab.Certain {
					t.Errorf("the pass reports %s at %q, want certain as without the ceiling", peer, got)
				}
			}
			if minimum == vocab.Possible {
				if got := reported["DS1001 Build"]; got != vocab.Possible {
					t.Errorf("the pass reports Build at %q, want possible: its component holds no edge endpoint", got)
				}
			}
		})
	}
}

// A report the run keeps to a positive maximum finding count, or that deadset
// marks finite, takes no published-API ceiling, so its selection and its answers
// are the ones the run gives without it.
func TestAFiniteReportTakesNoCeiling(t *testing.T) {
	t.Parallel()
	for name, finite := range map[string]func(*config.Config){
		"a positive maximum": func(c *config.Config) { c.Reporters.MaxFindings = 1 },
		"reporters.finite":   func(c *config.Config) { c.Reporters.Finite = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resolved := libraryConfig()
			resolved.Analysis.MinConfidence = vocab.Probable
			finite(&resolved)
			consumers := Consumers{Declared: []string{theConsumer}, Loaded: []string{theConsumer}}
			result := computed(t, inputOf(t, "published-ceiling.txtar", resolved, consumers), declarationEmitters())

			if got := findingOf(t, result.Findings, vocab.UnusedExported, "Resume").Confidence; got != vocab.Certain {
				t.Errorf("the pass reports Resume at %q, want certain", got)
			}
			if len(result.Withheld) != 0 {
				t.Errorf("the pass withholds %v, want nothing", summary(result.Withheld))
			}
		})
	}
}
