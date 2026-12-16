package run

import (
	"context"
	"os"

	"github.com/cplieger/deadset-go/v2/internal/config"
	"github.com/cplieger/deadset-go/v2/internal/edges"
	"github.com/cplieger/deadset-go/v2/internal/exempt"
	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/findings"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"github.com/cplieger/deadset-spec/v8/report"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// Prepared is the exemption stage under one mode: one exemption set per
// configuration, over the resolver the load built. No suppression record changes
// it, so the rounds of a baseline write share one.
type Prepared struct {
	*Loaded

	// unseen is every production declaration outside programs may call
	// ([findings.Unseen]).
	unseen map[inventory.SymbolID]bool

	// filled is every field a class keeps only at the class possible and no class
	// retains ([exempt.Computed.Filled]).
	filled map[inventory.SymbolID]bool

	// arriving is every enumerated member whose type's values may arise other
	// than by a member's name ([exempt.Computed.Arriving]).
	arriving map[inventory.SymbolID]bool

	// mayRead is every field a reader the reference graph does not see may read
	// under some configuration ([exempt.MayRead]).
	mayRead map[inventory.SymbolID]bool

	// Edges is the target's declared cross-language edges, which the
	// generated-file class and the findings pass read and a verb that stops at
	// the load stage never reads.
	Edges *edges.Document

	// Locals is every constant a function body declares that a class retains
	// ([exempt.Computed.Locals]).
	Locals []exempt.RetainedLocal

	Exemptions []exempt.Exemption

	// testEvidence is the exemption evidence a test file carries, which the mode
	// does not hold and the sweep counts as test references.
	testEvidence []exempt.Exemption

	// unread is every entry of the tree some configuration's rule N could not
	// read ([exempt.Computed.Unread]), each once.
	unread []string

	// Mode is the reference mode every later stage of the run reads.
	Mode facts.Mode
}

// Prepare runs the exemption classes of every configuration under the production
// mode where production is set and the plain mode otherwise. The classes compute
// under the mode the sweep runs in: a test that marshals a value is evidence of a use
// that test makes, which a production sweep does not count. It reads the target's
// edges document first, and a refused one ends it ([edges.Read]).
func (l *Loaded) Prepare(ctx context.Context, production bool) (*Prepared, error) {
	declared, refused := edges.Read(ctx, l.Root)
	if refused != nil {
		return nil, refused
	}
	p := &Prepared{
		Edges:  declared,
		Loaded: l,
		Mode: facts.Mode{
			Production:              production,
			ConsumerTestsProduction: l.req.Config.Analysis.ConsumerTestsProduction,
		},
		filled:   make(map[inventory.SymbolID]bool),
		arriving: make(map[inventory.SymbolID]bool),
		mayRead:  make(map[inventory.SymbolID]bool),
	}
	options := exemptOptions(&l.req.Config)
	options.EdgeSides = make(map[string]bool)
	for _, side := range declared.Own(string(vocab.Go)) {
		options.EdgeSides[side.Symbol] = true
	}
	for i := range l.loads.Len() {
		one, err := l.loads.At(i)
		if err != nil {
			return nil, err
		}
		program, err := exempt.NewProgram(&exempt.Loaded{
			Result:     one.Result,
			Resolve:    one.Resolve,
			Facts:      one.Facts,
			Symbols:    one.Symbols,
			Root:       l.Root,
			Read:       os.ReadFile,
			ReadDir:    os.ReadDir,
			Stat:       os.Stat,
			References: l.Merged.References,
			Options:    options,
			Mode:       p.Mode,
		})
		if err != nil {
			return nil, err
		}
		computed, err := exempt.Compute(program, exempt.Detectors)
		if err != nil {
			return nil, err
		}
		p.add(&computed)
		for _, id := range exempt.MayRead(program, l.Merged.Tests.Support) {
			p.mayRead[id] = true
		}
	}
	p.Exemptions = l.Merged.Uncalled.Withdrawn(p.Exemptions)
	p.testEvidence = l.Merged.Uncalled.Withdrawn(p.testEvidence)
	var err error
	p.unseen, err = findings.Unseen(&findings.Input{Config: &l.req.Config, Merged: l.Merged, Per: l.loads, Root: l.Root, Consumers: l.consumers()})
	if err != nil {
		return nil, err
	}
	return p, nil
}

// add records what the classes computed over one configuration.
func (p *Prepared) add(computed *exempt.Computed) {
	p.Exemptions = append(p.Exemptions, computed.Held...)
	p.testEvidence = append(p.testEvidence, computed.TestEvidence...)
	for i := range computed.Filled {
		p.filled[computed.Filled[i].ID] = true
	}
	p.Locals = append(p.Locals, computed.Locals...)
	for _, id := range computed.Arriving {
		p.arriving[id] = true
	}
	for _, path := range computed.Unread {
		if !scope.Listed(p.unread, path) {
			p.unread = append(p.unread, path)
		}
	}
}

// exemptOptions is the whole of the configuration that reaches an exemption class.
func exemptOptions(cfg *config.Config) exempt.Options {
	return exempt.Options{
		Disabled: cfg.Exemptions.Disabled,
		TemplateDelimiters: exempt.Delimiters{
			Left:  cfg.Analysis.TemplateDelimiters.Left,
			Right: cfg.Analysis.TemplateDelimiters.Right,
		},
		TemplateDirs:     cfg.Analysis.TemplateDirs,
		IncludeGenerated: cfg.Analysis.IncludeGenerated,
		PublishedAPI:     cfg.Target.Kind == report.TargetKindLibrary,
	}
}
