package exempt

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// verbRefs spells the references of one type's members in the verbs fixture.
func verbRefs(typeName string, members ...string) []string {
	return qualify("example.com/verbs", typeName, members...)
}

func TestFormatVerbContractRetainsTheMethodEveryVerbFamilyCalls(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "format-verb-firing.txtar", Options{})
	refs := retainedRefs(t, shared, vocab.FormatVerbContract)

	for _, test := range []struct {
		family   string
		typeName string
		want     []string
	}{
		{family: "the default verb", typeName: "VerbV", want: verbRefs("VerbV", "String")},
		{family: "the string verb through a pointer", typeName: "VerbS", want: verbRefs("VerbS", "String")},
		{family: "the quoted verb with a width and a precision", typeName: "VerbQ", want: verbRefs("VerbQ", "String")},
		{family: "the lower-case hexadecimal verb", typeName: "VerbX", want: verbRefs("VerbX", "String")},
		{family: "the upper-case hexadecimal verb", typeName: "VerbUpperX", want: verbRefs("VerbUpperX", "String")},
		{family: "a form carrying no format string", typeName: "BarePrint", want: verbRefs("BarePrint", "String")},
		{family: "the other form carrying none", typeName: "BarePrintln", want: verbRefs("BarePrintln", "String")},
		{family: "the operand an explicit index selects", typeName: "IndexChosen", want: verbRefs("IndexChosen", "String")},
		{family: "the operand an explicit index steps over", typeName: "IndexSkipped", want: nil},
		{family: "a format string the call computes", typeName: "Computed", want: verbRefs("Computed", "Name", "String")},
		{family: "operands spread from a slice", typeName: "Spread", want: verbRefs("Spread", "String")},
		{family: "an operand past the format's last verb", typeName: "Surplus", want: verbRefs("Surplus", "String")},
		{family: "the wrapping verb of the error-construction function", typeName: "Wrapped", want: verbRefs("Wrapped", "Error")},
		{family: "an element of a container", typeName: "Element", want: verbRefs("Element", "String")},
		{family: "a method of the retained name in another shape", typeName: "Shaped", want: verbRefs("Shaped", "Name")},
	} {
		t.Run(strings.ReplaceAll(test.family, " ", "_"), func(t *testing.T) {
			got := membersOf(refs, test.typeName)
			if !slices.Equal(got, test.want) {
				t.Errorf("FormatVerbContractDetector(format-verb-firing.txtar) retained, for %s reaching %s,\ngot  %v\nwant %v",
					test.typeName, test.family, got, test.want)
			}
		})
	}
}

// facilityRefs spells the references of one type's members in the facilities
// fixture.
func facilityRefs(typeName string, members ...string) []string {
	return qualify("example.com/facilities", typeName, members...)
}

func TestFormatVerbContractRetainsTheMethodEveryFacilityCalls(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "format-verb-facilities.txtar", Options{})
	refs := retainedRefs(t, shared, vocab.FormatVerbContract)

	for _, test := range []struct {
		facility string
		typeName string
		want     []string
	}{
		{facility: "a print function of the logging package", typeName: "LogPrinted", want: facilityRefs("LogPrinted", "String")},
		{facility: "a fatal function of the logging package", typeName: "FatalPrinted", want: facilityRefs("FatalPrinted", "String")},
		{facility: "a method of the logging package's logger", typeName: "LoggerPrinted", want: facilityRefs("LoggerPrinted", "String")},
		{facility: "a log method of the concrete testing type", typeName: "TestLogged", want: facilityRefs("TestLogged", "String")},
		{facility: "the same method through the testing interface", typeName: "InterfaceLogged", want: facilityRefs("InterfaceLogged", "String")},
		{facility: "a logging function of the structured-logging package", typeName: "Structured", want: facilityRefs("Structured", "String")},
		{facility: "a method of the structured logger", typeName: "LoggerStructured", want: facilityRefs("LoggerStructured", "String")},
		{facility: "an attribute constructor", typeName: "Attributed", want: facilityRefs("Attributed", "String")},
		{facility: "a wrapper two forwards from the formatting package", typeName: "Forwarded", want: facilityRefs("Forwarded", "String")},
		{facility: "a wrapper carrying no format string", typeName: "Listed", want: facilityRefs("Listed", "String")},
		{facility: "a wrapper whose format string its caller does not write", typeName: "Fixed", want: facilityRefs("Fixed", "String")},
	} {
		t.Run(strings.ReplaceAll(test.facility, " ", "_"), func(t *testing.T) {
			got := membersOf(refs, test.typeName)
			if !slices.Equal(got, test.want) {
				t.Errorf("FormatVerbContractDetector(format-verb-facilities.txtar) retained, for %s reaching %s,\ngot  %v\nwant %v",
					test.typeName, test.facility, got, test.want)
			}
		})
	}
}

func TestFormatVerbContractNamesTheFacilityThatFormatted(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "format-verb-facilities.txtar", Options{})
	symbols := shared.inventory(t)
	refs := make(map[inventory.SymbolID]string, len(symbols))
	for i := range symbols {
		refs[symbols[i].ID] = symbols[i].Ref
	}

	type record struct{ ref, site, detail string }
	var got []record
	for _, e := range retained(t, shared, vocab.FormatVerbContract) {
		got = append(got, record{ref: refs[e.ID], site: e.Site.String(), detail: e.Detail})
	}

	// A verb-less facility records the call it was formatted by and no verb, and a
	// wrapper is named as the function of the analysed program that it is.
	want := []record{
		{"go://example.com/facilities#LogPrinted.String", "log_package.go:33:48", "formatted by log.Printf under %s"},
		{"go://example.com/facilities#FatalPrinted.String", "log_package.go:36:50", "formatted by log.Fatalf under %q"},
		{"go://example.com/facilities#LoggerPrinted.String", "log_package.go:39:62", "formatted by (*log.Logger).Println"},
		{"go://example.com/facilities#Structured.String", "slog_calls.go:33:66", "formatted by log/slog.Info"},
		{"go://example.com/facilities#LoggerStructured.String", "slog_calls.go:36:88", "formatted by (*log/slog.Logger).Warn"},
		{"go://example.com/facilities#Attributed.String", "slog_calls.go:39:70", "formatted by log/slog.Any"},
		{"go://example.com/facilities#TestLogged.String", "testing_methods.go:25:62", "formatted by (*testing.common).Logf under %v"},
		{"go://example.com/facilities#InterfaceLogged.String", "testing_methods.go:28:69", "formatted by (testing.TB).Log"},
		{"go://example.com/facilities#Forwarded.String", "wrappers.go:50:62", "formatted by example.com/facilities.logf under %s"},
		{"go://example.com/facilities#Listed.String", "wrappers.go:53:52", "formatted by example.com/facilities.logAll"},
		{"go://example.com/facilities#Fixed.String", "wrappers.go:57:52", "formatted by example.com/facilities.logFixed"},
	}
	slices.SortFunc(got, func(a, b record) int { return strings.Compare(a.site, b.site) })
	slices.SortFunc(want, func(a, b record) int { return strings.Compare(a.site, b.site) })
	if !slices.Equal(got, want) {
		t.Errorf("FormatVerbContractDetector(format-verb-facilities.txtar) recorded\ngot  %+v\nwant %+v", got, want)
	}
}

// No verb of the quiet fixture calls a method, so the class retains none; a struct
// a numeric verb or the sharp flag prints still has its fields printed, which reads
// them.
func TestFormatVerbContractRetainsNoMethodWhereNoVerbAsksForAString(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "format-verb-quiet.txtar", Options{})
	want := []string{"go://example.com/verbs#Numeric.Count", "go://example.com/verbs#Sharp.Name"}
	if got := retainedRefs(t, shared, vocab.FormatVerbContract); !slices.Equal(got, want) {
		t.Errorf("FormatVerbContractDetector(format-verb-quiet.txtar) retained %v, want only the printed fields %v", got, want)
	}
}

func TestFormatVerbContractNamesTheClassTheVerbAndTheSite(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "format-verb-firing.txtar", Options{})
	symbols := shared.inventory(t)
	refs := make(map[inventory.SymbolID]string, len(symbols))
	for i := range symbols {
		refs[symbols[i].ID] = symbols[i].Ref
	}

	type record struct{ ref, class, site, detail string }
	var got []record
	for _, e := range retained(t, shared, vocab.FormatVerbContract) {
		got = append(got, record{ref: refs[e.ID], class: e.Class, site: e.Site.String(), detail: e.Detail})
	}

	want := []record{
		{"go://example.com/verbs#BarePrint.String", "format-verb-contract", "bare_forms.go:31:57", "formatted by fmt.Sprint"},
		{"go://example.com/verbs#BarePrintln.String", "format-verb-contract", "bare_forms.go:34:87", "formatted by fmt.Fprintln"},
		{"go://example.com/verbs#Computed.Name", "format-verb-contract", "computed.go:17:84", "formatted by fmt.Sprintf under every verb it may carry"},
		{"go://example.com/verbs#Computed.String", "format-verb-contract", "computed.go:17:84", "formatted by fmt.Sprintf under every verb it may carry"},
		{"go://example.com/verbs#VerbV.String", "format-verb-contract", "default_verb.go:17:57", "formatted by fmt.Sprintf under %v"},
		{"go://example.com/verbs#Element.String", "format-verb-contract", "elements.go:17:73", "formatted by fmt.Sprintf under %v"},
		{"go://example.com/verbs#VerbX.String", "format-verb-contract", "hex_verbs.go:31:79", "formatted by fmt.Fprintf under %x"},
		{"go://example.com/verbs#VerbUpperX.String", "format-verb-contract", "hex_verbs.go:34:80", "formatted by fmt.Appendf under %X"},
		{"go://example.com/verbs#IndexChosen.String", "format-verb-contract", "indexed.go:25:39", "formatted by fmt.Sprintf under %s"},
		{"go://example.com/verbs#VerbQ.String", "format-verb-contract", "quoted_verb.go:17:61", "formatted by fmt.Sprintf under %q"},
		{"go://example.com/verbs#Spread.String", "format-verb-contract", "spread.go:15:63", "formatted by fmt.Sprintf under every verb it may carry"},
		{"go://example.com/verbs#VerbS.String", "format-verb-contract", "string_verb.go:17:58", "formatted by fmt.Sprintf under %s"},
		{"go://example.com/verbs#Surplus.String", "format-verb-contract", "surplus.go:15:75", "formatted by fmt.Sprintf past the format's last verb"},
		{"go://example.com/verbs#Wrapped.Error", "format-verb-contract", "wrapped.go:17:68", "formatted by fmt.Errorf under %w"},
		{"go://example.com/verbs#Shaped.Name", "format-verb-contract", "shaped.go:12:63", "formatted by fmt.Sprintf under %v"},
	}
	slices.SortFunc(got, func(a, b record) int { return strings.Compare(a.site, b.site) })
	slices.SortFunc(want, func(a, b record) int { return strings.Compare(a.site, b.site) })
	if !slices.Equal(got, want) {
		t.Errorf("FormatVerbContractDetector(format-verb-firing.txtar) recorded\ngot  %+v\nwant %+v", got, want)
	}
}

// TestStringOperandsBindsTheOperandsTheFormattingPackageAsksForAString pins the
// format-string grammar against what the formatting package does with the same
// string: each want below is the set of operand positions the package asks for a
// string, over operands whose string method records the call.
func TestStringOperandsBindsTheOperandsTheFormattingPackageAsksForAString(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		format string
		verbs  string
		count  int
		want   []int
	}{
		{format: "%v", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%s", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%q", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%x", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%X", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%d", verbs: stringVerbs, count: 1, want: nil},
		{format: "%T", verbs: stringVerbs, count: 1, want: nil},
		{format: "%p", verbs: stringVerbs, count: 1, want: nil},
		{format: "%#v", verbs: stringVerbs, count: 1, want: nil},
		{format: "%#+v", verbs: stringVerbs, count: 1, want: nil},
		{format: "%+v", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%#x", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%#q", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%d %s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%d%%%s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "100%% done: %s", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%[2]s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%[2]s %s", verbs: stringVerbs, count: 3, want: []int{1, 2}},
		{format: "%[3]s", verbs: stringVerbs, count: 2, want: nil},
		{format: "%-8.4q", verbs: stringVerbs, count: 1, want: []int{0}},
		{format: "%08.3f %s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%*s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%*d %s", verbs: stringVerbs, count: 3, want: []int{2}},
		{format: "%.*s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%*.*s", verbs: stringVerbs, count: 3, want: []int{2}},
		{format: "%6.2[1]f %[2]s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%.[1]s", verbs: stringVerbs, count: 2, want: []int{0}},
		{format: "%.[2]s", verbs: stringVerbs, count: 2, want: []int{1}},
		{format: "%!", verbs: stringVerbs, count: 1, want: nil},
		{format: "%q %x %X %v %s", verbs: stringVerbs, count: 5, want: []int{0, 1, 2, 3, 4}},
		{format: "%w", verbs: stringVerbs, count: 1, want: nil},
		{format: "%w", verbs: stringVerbs + wrapVerb, count: 1, want: []int{0}},
		{format: "%w and %w", verbs: stringVerbs + wrapVerb, count: 2, want: []int{0, 1}},
		{format: "%s: %w", verbs: stringVerbs + wrapVerb, count: 2, want: []int{0, 1}},
	} {
		t.Run(strings.ReplaceAll(test.format, " ", "_")+"/"+test.verbs, func(t *testing.T) {
			var got []int
			for _, op := range stringOperands(test.format, test.count, test.verbs).bound {
				got = append(got, op.at)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("stringOperands(%q, %d, %q) bound %v, want %v", test.format, test.count, test.verbs, got, test.want)
			}
		})
	}
}

// TestStringOperandsReportsHowFarTheVerbsReachedAndWhetherAnIndexAppeared pins
// the two answers the surplus rule reads: the formatting package renders every
// operand past the last one a verb consumed, and stops doing so once the format
// has selected an operand by an explicit index.
func TestStringOperandsReportsHowFarTheVerbsReachedAndWhetherAnIndexAppeared(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		format        string
		wantReached   int
		wantReordered bool
	}{
		{format: "", wantReached: 0, wantReordered: false},
		{format: "none", wantReached: 0, wantReordered: false},
		{format: "%d", wantReached: 1, wantReordered: false},
		{format: "%d %s", wantReached: 2, wantReordered: false},
		{format: "%", wantReached: 0, wantReordered: false},
		{format: "%[1]d", wantReached: 1, wantReordered: true},
		{format: "%s %[1]d", wantReached: 1, wantReordered: true},
		{format: "%.[1]s", wantReached: 1, wantReordered: true},
		{format: "%[1]6d", wantReached: 1, wantReordered: true},
		// An index after a width and a precision is no index: the formatting
		// package reads the opening bracket as the verb.
		{format: "%6.2[1]f", wantReached: 1, wantReordered: false},
		{format: "%*d", wantReached: 2, wantReordered: false},
	} {
		t.Run(strings.ReplaceAll(test.format, " ", "_"), func(t *testing.T) {
			scan := stringOperands(test.format, 8, stringVerbs)
			if scan.reached != test.wantReached || scan.reordered != test.wantReordered {
				t.Errorf("stringOperands(%q, 8, %q) reached %d reordered %t, want reached %d reordered %t",
					test.format, stringVerbs, scan.reached, scan.reordered, test.wantReached, test.wantReordered)
			}
		})
	}
}

// The machinery formats the exported fields of a value at any depth and calls each
// field type's own method there, through a defined struct type, a struct type with
// no name, a collection and an embedded field alike. An unexported field is printed
// without a method call, and an interface-typed field holds a type the walk does
// not see.
func TestFormatVerbContractRetainsTheMethodsOfTheFieldsItFormats(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "format-verb-fields.txtar", Options{}), vocab.FormatVerbContract)

	for _, test := range []struct {
		reach    string
		typeName string
		want     []string
	}{
		{reach: "an exported field", typeName: "Level", want: qualify("example.com/fields", "Level", "Error")},
		{reach: "a field of a defined struct type", typeName: "Code", want: qualify("example.com/fields", "Code", "Error")},
		{reach: "a field of a struct type with no name", typeName: "Tag", want: qualify("example.com/fields", "Tag", "String")},
		{reach: "an element of a slice field", typeName: "Item", want: qualify("example.com/fields", "Item", "String")},
		{reach: "a value of a defined map type", typeName: "Value", want: qualify("example.com/fields", "Value", "String")},
		{reach: "an embedded field", typeName: "Base", want: qualify("example.com/fields", "Base", "String")},
		{reach: "an embedded field of an unexported type whose method is promoted", typeName: "local", want: qualify("example.com/fields", "local", "String")},
		{reach: "an unexported field", typeName: "Hidden", want: nil},
		{reach: "an interface-typed field", typeName: "Behind", want: nil},
	} {
		t.Run(test.typeName, func(t *testing.T) {
			if got := membersOf(refs, test.typeName); !slices.Equal(got, test.want) {
				t.Errorf("FormatVerbContractDetector(format-verb-fields.txtar) retained, for %s reached through %s,\ngot  %v\nwant %v",
					test.typeName, test.reach, got, test.want)
			}
		})
	}
}

// The runtime's panic printer calls Error, or else String, on what panic is handed:
// a value of the type or a pointer to it keeps the type's method, with the embedded
// fields on the path to a promoted one, a struct with no name the method it has by
// promotion, and a generic type's method where it may have the form at the value's
// instantiation. An argument of an interface or type-parameter type, or a pointer
// to a type parameter, keeps every String and Error method of the program that
// takes nothing and returns a string or a type parameter, only Error where the
// argument's interface declares it. Each archive holds one panic site and its own
// control, so no site answers for another's.
func TestFormatVerbContractRetainsWhatThePanicPrinterCalls(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		archive string
		want    []string
	}{
		{archive: "panic-printer-consumer-panic.txtar", want: qualify("example.com/target", "code", "String")},
		{archive: "panic-printer-unfollowed-promotion.txtar", want: slices.Concat(qualify("example.com/promotion", "inner", "Error"), qualify("example.com/promotion", "wrapper", "inner"))},
		{archive: "panic-printer-method-type-parameter.txtar"},
		{archive: "panic-printer-standard-must.txtar", want: qualify("example.com/standardmust", "failure", "Error")},
		{archive: "panic-printer-error-method.txtar", want: qualify("example.com/panics", "PanicError", "Error")},
		{archive: "panic-printer-string-method.txtar", want: qualify("example.com/strvalue", "code", "String")},
		{archive: "panic-printer-string-pointer-method.txtar", want: qualify("example.com/strpointer", "label", "String")},
		{archive: "panic-printer-promoted-field.txtar", want: slices.Concat(qualify("example.com/promoted", "inner", "Error"), qualify("example.com/promoted", "wrapper", "inner"))},
		{archive: "panic-printer-generic-method.txtar", want: qualify("example.com/genericmethod", "msg", "String")},
		{archive: "panic-printer-generic-method-int.txtar"},
		{archive: "panic-printer-generic-alias.txtar", want: qualify("example.com/genericalias", "msg", "String")},
		{archive: "panic-printer-unnamed-struct.txtar", want: qualify("example.com/unnamed", "inner", "Error")},
		{archive: "panic-printer-interface-argument.txtar", want: qualify("example.com/unfollowed", "wrapped", "Error")},
		{archive: "panic-printer-reflect-value.txtar", want: qualify("example.com/reflected", "code", "String")},
		{archive: "panic-printer-type-argument.txtar", want: qualify("example.com/typeargs", "code", "String")},
		{archive: "panic-printer-constraint-type-parameter.txtar", want: qualify("example.com/boundparam", "codes", "String")},
		{archive: "panic-printer-union-constraint.txtar", want: qualify("example.com/union", "code", "String")},
		{archive: "panic-printer-type-parameter-pointer.txtar", want: qualify("example.com/typepointer", "code", "String")},
		{archive: "panic-printer-unnamed-pointer-promotion.txtar", want: qualify("example.com/pointerpromotion", "code", "String")},
		{archive: "panic-printer-generic-conversion.txtar", want: qualify("example.com/genericconv", "mark", "String")},
		{archive: "panic-printer-error-precedence.txtar", want: slices.Concat(qualify("example.com/precedence", "first", "Error"), qualify("example.com/precedence", "second", "Error"))},
		{archive: "panic-printer-redeclared-value.txtar", want: qualify("example.com/redeclared", "code", "String")},
		{archive: "panic-printer-map-key.txtar", want: qualify("example.com/mapkey", "code", "String")},
	} {
		t.Run(test.archive, func(t *testing.T) {
			t.Parallel()
			want := slices.Sorted(slices.Values(test.want))
			if got := retainedRefs(t, analysisOf(t, test.archive, Options{}), vocab.FormatVerbContract); !slices.Equal(got, want) {
				t.Errorf("FormatVerbContractDetector(%s) retained\n%v\nwant\n%v", test.archive, got, want)
			}
		})
	}
}
