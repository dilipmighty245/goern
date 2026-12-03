//go:build cgo

package passes_test

import (
	"testing"

	"goern/cpg/schema"
	"goern/query/taint"
)

// Every parameter has an out-parameter, as Joern's MethodDecoratorPass creates:
// an AST child of the method that carries the parameter's name and index and is
// linked from the in-parameter by PARAMETER_LINK.
func TestEveryParameterHasALinkedOutParameter(tester *testing.T) {
	code := "class A:\n    def m(self, first, second=1, *rest, **named):\n        return first\ndef f(x):\n    pass\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	first, end := store.NodeRange(schema.MethodParameterIn)
	count := 0
	for in := first; in < end; in++ {
		count++
		cursor := store.Out(in, schema.ParameterLink)
		if !cursor.Next() {
			tester.Fatalf("parameter %q has no PARAMETER_LINK", store.String(in, schema.Name))
		}
		out := cursor.Node()
		if store.NodeKind(out) != schema.MethodParameterOut || store.String(out, schema.Name) != store.String(in, schema.Name) ||
			store.Int(out, schema.Index) != store.Int(in, schema.Index) || store.Byte(out, schema.IsVariadic) != store.Byte(in, schema.IsVariadic) {
			tester.Fatalf("out-parameter %d does not mirror %q", out, store.String(in, schema.Name))
		}
	}
	outFirst, outEnd := store.NodeRange(schema.MethodParameterOut)
	if count != 6 || int(outEnd-outFirst) != count {
		tester.Fatalf("in=%d out=%d", count, outEnd-outFirst)
	}
}

// What a callee stores into a parameter reaches the argument at the call site,
// through the callee's out-parameter (Joern's output-argument expansion).
func TestCalleesDefineTheirOutputArguments(tester *testing.T) {
	for _, test := range pyOutputCases {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

// Joern follows what a callee stores into an argument only while no call context is
// open. NestedOutputArguments lifts that, with the call sites matched, so a store
// made by a callee of a callee reaches the original argument, and only that one.
func TestNestedOutputArgumentsAreOptIn(tester *testing.T) {
	const fill = "def fill(buffer):\n    buffer.append(source())\n"
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		nested     bool
		want       bool
	}{
		{"default_follows_joern", fill + "def outer(box):\n    fill(box)\ndef run():\n    data = []\n    outer(data)\n    sink(data)\n", 8, false, false},
		{"opt_in_follows_the_nested_store", fill + "def outer(box):\n    fill(box)\ndef run():\n    data = []\n    outer(data)\n    sink(data)\n", 8, true, true},
		{"three_levels", fill + "def middle(box):\n    fill(box)\ndef outer(box):\n    middle(box)\ndef run():\n    data = []\n    outer(data)\n    sink(data)\n", 10, true, true},
		{"call_sites_stay_matched", fill + "def outer(box):\n    fill(box)\ndef quiet(box):\n    pass\ndef run():\n    first = []\n    second = []\n    outer(first)\n    quiet(second)\n    sink(second)\n", 12, true, false},
		{"constant_store_in_the_nested_callee", "def fill(buffer):\n    buffer.append('constant')\ndef outer(box):\n    fill(box)\ndef run():\n    data = []\n    source()\n    outer(data)\n    sink(data)\n", 9, true, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result, err := flowWith(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine), taint.Options{NestedOutputArguments: test.nested})
			if err != nil {
				tester.Fatal(err)
			}
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}
