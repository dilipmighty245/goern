//go:build cgo

package passes_test

import "testing"

// A function passed as a value to a call binds its parameters to the receiver of
// that call (Joern's TaskCreator.paramToMethodRefCallReceivers): the callee is
// assumed to feed the receiver's elements to the callback.
func TestCallbackParametersAreBoundToTheReceiver(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
		{"lambda_argument", "def run():\n    items = source()\n    items.each(lambda x: sink(x))\n", 3, true},
		{"lambda_with_several_parameters", "def run():\n    items = source()\n    items.each(lambda a, b: sink(b))\n", 3, true},
		{"receiver_is_not_tainted", "def run():\n    items = []\n    source()\n    items.each(lambda x: sink(x))\n", 4, false},
		{"no_receiver", "def run():\n    data = source()\n    apply(lambda x: sink(x))\n", 3, false},
		{"lambda_stored_first_is_not_a_method_reference_argument", "def run():\n    items = source()\n    f = lambda x: sink(x)\n    items.each(f)\n", 3, false},
		{"receiver_is_a_call_result", "def make():\n    return source()\ndef run():\n    make().each(lambda x: sink(x))\n", 4, true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}
