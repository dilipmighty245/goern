//go:build cgo

package passes_test

import "testing"

// box has two fields and the ways of storing into them: directly, through a nested call, and through an
// argument that is the receiver itself.
const javaBox = `static class Box {
    int v;
    int w;
    void setV(int x) { v = x; }
    void setW(int x) { this.w = x; }
    void viaSetV(int x) { setV(x); }
    void viaHelper(int x) { fill(this, x); }
    static void fill(Box target, int x) { target.w = x; }
}
`

// What a callee stores into one member of the receiver reaches the same member at the call site, and the
// whole receiver, but not the other members: a callee that wrote this.v did not write this.w.
func TestCalleeStoresReachOnlyTheMembersTheyWrote(tester *testing.T) {
	const lines = 9 // the lines of javaBox
	for _, test := range []struct {
		name, call, read string
		want             bool
	}{
		{"written_member", "b.setV(source());", "b.v", true},
		{"sibling_member", "b.setV(source());", "b.w", false},
		{"whole_receiver", "b.setV(source());", "b", true},
		{"written_through_this", "b.setW(source());", "b.w", true},
		{"sibling_of_this_store", "b.setW(source());", "b.v", false},
		{"nested_callee", "b.viaSetV(source());", "b.v", true},
		{"sibling_of_nested_callee", "b.viaSetV(source());", "b.w", false},
		{"receiver_passed_whole", "b.viaHelper(source());", "b.w", true},
		{"sibling_of_receiver_passed_whole", "b.viaHelper(source());", "b.v", false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			code := javaBox + "static void f() {\n    Box b = new Box();\n    " + test.call + "\n    sink(" + test.read + ");\n}\n"
			store, _ := analyzeJavaCase(tester, code)
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, lines+4))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want flow=%v", len(result.Paths), test.want)
			}
		})
	}
}
