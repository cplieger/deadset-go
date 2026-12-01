package exempt

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

func TestTheReflectWalkRetainsWhatEachAssertionOnInterfaceConverts(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "reflect-walk.txtar", Options{}), vocab.EncodingReflection)
	var got []string
	for _, ref := range refs {
		// The walk also reads every field it reaches (a reflective field walk), so
		// only the methods of the asserted types t1 to t7 are compared here.
		if name := strings.TrimPrefix(ref, "go://example.com/rwalk#"); strings.HasPrefix(name, "t") && strings.Contains(name, ".") {
			got = append(got, name)
		}
	}
	want := []string{"t1.M", "t2.M", "t3.M", "t5.M", "t6.M", "t7.M", "t7.hint7"}
	if !slices.Equal(got, want) {
		t.Errorf("EncodingReflectionDetector(reflect-walk.txtar) retained %v, want %v: t1b is a field no constant index selects, t4 a field Interface panics on, t5.extra a method the asserted interface does not require", got, want)
	}
}

// A generic bind filling a struct by reflection reaches a field's method only
// through reflect.TypeAssert[I](fv), which is the assertion fv.Interface().(I),
// so the method I requires is retained.
func TestReflectTypeAssertInAGenericBindRetainsWhatItsInterfaceRequires(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "reflect-type-assert-bind.txtar", Options{}), vocab.EncodingReflection)
	if !slices.Contains(got, "go://example.com/rtab#limit.Range") {
		t.Errorf("EncodingReflectionDetector(reflect-type-assert-bind.txtar) retained %v, want limit.Range among them", got)
	}
}

// The control of the reflect.TypeAssert case: the same bind spelling the
// assertion fv.Interface().(I) retains the method I requires.
func TestAnInterfaceAssertionInAGenericBindRetainsWhatItsInterfaceRequires(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "reflect-interface-assert-bind.txtar", Options{}), vocab.EncodingReflection)
	if !slices.Contains(got, "go://example.com/riab#limit.Range") {
		t.Errorf("EncodingReflectionDetector(reflect-interface-assert-bind.txtar) retained %v, want limit.Range among them", got)
	}
}

// reflect.TypeAssert[I](v) is the assertion v.Interface().(I), and Methods and
// Fields reach what Method and Field reach.
func TestTheGenericAndIteratorEntryPointsOfReflectRetainWhatTheirCallsReach(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "reflect-type-assert.txtar", Options{}), vocab.EncodingReflection)
	var got []string
	for _, ref := range refs {
		got = append(got, strings.TrimPrefix(ref, "go://example.com/rta#"))
	}
	for _, want := range []string{"seq.Range", "hook.Start", "row.id", "row.name"} {
		if !slices.Contains(got, want) {
			t.Errorf("EncodingReflectionDetector(reflect-type-assert.txtar) retained %v, want %s among them", got, want)
		}
	}
	if slices.Contains(got, "seq.extra") {
		t.Errorf("EncodingReflectionDetector(reflect-type-assert.txtar) retained seq.extra, which ranged does not require")
	}
}

// A value reflect.Zero, reflect.New or reflect.MakeSlice builds from a type
// reflect.TypeOf, reflect.TypeFor or a value's Type gives, walked through Elem,
// Field(i).Type, Key, In and Out, is a value of the type the walk reaches, so an
// assertion on it, through reflect.TypeAssert or Interface, retains on that type
// the method the asserted interface requires and nothing else.
func TestAValueBuiltFromAWalkedTypeRetainsWhatTheAssertedInterfaceRequires(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "reflect-type-walk.txtar", Options{}), vocab.EncodingReflection)
	var got []string
	for _, ref := range refs {
		if name := strings.TrimPrefix(ref, "go://example.com/rtw#"); strings.Contains(name, ".") {
			got = append(got, name)
		}
	}
	want := []string{
		"zeroField.Range", "viaInterface.Range", "newed.Range", "forElem.Range", "forKey.Range",
		"forIn.Range", "forOut.Range", "sliced.Range", "forValue.Range",
	}
	for _, name := range want {
		if !slices.Contains(got, name) {
			t.Errorf("EncodingReflectionDetector(reflect-type-walk.txtar) retained %v, want %s among them", got, name)
		}
	}
	for _, name := range []string{"zeroField.extra", "viaInterface.extra", "newed.extra", "forElem.extra", "skipped.Range", "stray.Range"} {
		if slices.Contains(got, name) {
			t.Errorf("EncodingReflectionDetector(reflect-type-walk.txtar) retained %s: the walk computes each value's type, which %s is not a method ranged requires on", name, name)
		}
	}
}

// A decoder asserting an interface on the zero value of a field type it walked
// from reflect.TypeOf(v).Elem() and cached in a member retains, as a walk it
// cannot follow, every method of every type reachable from what the program hands
// to reflect.TypeOf, and nothing on a type no reflect call reaches.
func TestAZeroValueOfACachedFieldTypeRetainsWhatTheTypeOfOperandReaches(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "reflect-zero-decode.txtar", Options{}), vocab.EncodingReflection)
	if !slices.Contains(got, "go://example.com/rzd#waitMS.Range") {
		t.Errorf("EncodingReflectionDetector(reflect-zero-decode.txtar) retained %v, want waitMS.Range among them", got)
	}
	if slices.Contains(got, "go://example.com/rzd#stray.Range") {
		t.Errorf("EncodingReflectionDetector(reflect-zero-decode.txtar) retained stray.Range, which no reflect call reaches")
	}
}

// reflect.TypeAssert[I] taken as a value is the assertion of I on a receiver the
// walk cannot follow, which retains every method of every type it reaches.
func TestReflectTypeAssertTakenAsAValueRetainsAsAWalkThatCannotFollow(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "reflect-type-assert-value.txtar", Options{}), vocab.EncodingReflection)
	for _, want := range []string{"go://example.com/rtv#width.Range", "go://example.com/rtv#width.extra"} {
		if !slices.Contains(got, want) {
			t.Errorf("EncodingReflectionDetector(reflect-type-assert-value.txtar) retained %v, want %s among them", got, want)
		}
	}
}

// An assertion to an interface built from a type parameter, as a literal or as an
// interface the generic function declares, asserts what each instantiation makes,
// which retains every method of the field types the walk follows it to.
func TestAnAssertionToAnInterfaceOfATypeParameterRetainsTheFieldTypesMethods(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "reflect-assert-type-parameter.txtar", Options{}), vocab.EncodingReflection)
	for _, want := range []string{"go://example.com/rtp#lit.Get", "go://example.com/rtp#local.Get"} {
		if !slices.Contains(got, want) {
			t.Errorf("EncodingReflectionDetector(reflect-assert-type-parameter.txtar) retained %v, want %s among them", got, want)
		}
	}
	if slices.Contains(got, "go://example.com/rtp#idle.Unused") {
		t.Errorf("EncodingReflectionDetector(reflect-assert-type-parameter.txtar) retained %v, want no idle.Unused: idle is never handed to reflection", got)
	}
}

// reflect.TypeAssert[T] taken as a value, T a type parameter, is the assertion on
// a receiver the walk cannot follow.
func TestReflectTypeAssertOfATypeParameterTakenAsAValueRetainsAsAWalkThatCannotFollow(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "reflect-type-assert-value-type-parameter.txtar", Options{}), vocab.EncodingReflection)
	if !slices.Contains(got, "go://example.com/rtvp#held.Range") {
		t.Errorf("EncodingReflectionDetector(reflect-type-assert-value-type-parameter.txtar) retained %v, want held.Range among them", got)
	}
	if slices.Contains(got, "go://example.com/rtvp#idle.Unused") {
		t.Errorf("EncodingReflectionDetector(reflect-type-assert-value-type-parameter.txtar) retained %v, want no idle.Unused: idle is never handed to reflection", got)
	}
}

// The programs of the corpus fixtures on a generic assertion helper: an assertion
// to a type parameter, through reflect.TypeAssert[T] or v.Interface().(T), or to an
// interface built from one, asserts what each instantiation makes, so the method
// the instantiation reaches is retained and a method never handed to reflection
// is not.
func TestAGenericAssertionHelperRetainsWhatItsInstantiationReaches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ archive, module, reached string }{
		{"reflect-type-assert-helper.txtar", "tahelper", "seq.Range"},
		{"reflect-interface-assert-helper.txtar", "iahelper", "seq.Range"},
		{"reflect-interface-of-a-type-parameter.txtar", "gihelper", "cell.Get"},
	} {
		t.Run(tc.archive, func(t *testing.T) {
			t.Parallel()
			got := retainedRefs(t, analysisOf(t, tc.archive, Options{}), vocab.EncodingReflection)
			prefix := "go://example.com/" + tc.module + "#"
			if !slices.Contains(got, prefix+tc.reached) {
				t.Errorf("EncodingReflectionDetector(%s) retained %v, want %s among them", tc.archive, got, tc.reached)
			}
			if slices.Contains(got, prefix+"counter.Reset") {
				t.Errorf("EncodingReflectionDetector(%s) retained %v, want no counter.Reset: counter is never handed to reflection", tc.archive, got)
			}
		})
	}
}
