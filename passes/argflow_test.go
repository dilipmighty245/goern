//go:build cgo

package passes_test

import "testing"

// A call defines its identifier arguments (Joern's ReachingDefProblem
// definitionsOf): after buffer.add(value) the variable buffer holds what the call
// may have stored in it. The sink reads the variable on the line given.
func TestCallsDefineTheirIdentifierArguments(tester *testing.T) {
	const held = "class Holder:\n    def put(self, item):\n        self.item = item\n"
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
		{"unresolved_call_taints_the_receiver", "def run(buffer):\n    buffer.append(source())\n    sink(buffer)\n", 3, true},
		{"unresolved_call_taints_another_argument", "def run(target):\n    update(target, source())\n    sink(target)\n", 3, true},
		{"resolved_call_taints_the_receiver", held + "def run():\n    holder = Holder()\n    holder.put(source())\n    sink(holder)\n", 7, true},
		{"resolved_call_taints_a_keyword_argument_receiver", held + "def run():\n    holder = Holder()\n    holder.put(item=source())\n    sink(holder)\n", 7, true},
		{"resolved_callee_that_ignores_the_argument_leaves_the_receiver_clean", "def ignore(target, value):\n    pass\ndef run():\n    box = []\n    ignore(box, source())\n    sink(box)\n", 6, false},
		{"earlier_taint_survives_a_later_call", "def run(buffer):\n    buffer = source()\n    buffer.append('constant')\n    sink(buffer)\n", 4, true},
		{"constant_argument_adds_nothing", "def run(buffer):\n    data = source()\n    buffer.append('constant')\n    sink(buffer)\n", 4, false},
		{"taint_stored_after_the_read_does_not_reach_it", "def run(buffer):\n    sink(buffer)\n    buffer.append(source())\n", 2, false},
		{"reassignment_kills_the_call_definition", "def run(buffer):\n    buffer.append(source())\n    buffer = []\n    sink(buffer)\n", 4, false},
		{"other_variables_are_unaffected", "def run(buffer, other):\n    buffer.append(source())\n    sink(other)\n", 3, false},
		{"branch_keeps_the_call_definition", "def run(buffer, flag):\n    if flag:\n        buffer.append(source())\n    sink(buffer)\n", 4, true},
		{"loop_carries_the_call_definition", "def run(buffer, items):\n    for item in items:\n        buffer.append(source())\n    sink(buffer)\n", 4, true},
		{"result_is_still_linked", "def run(buffer):\n    out = buffer.pop(source())\n    sink(out)\n", 3, true},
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

// A path reports the calls whose arguments it crosses, so a flow through the
// assumption that an argument was stored into the receiver is never mistaken
// for a flow of the value itself.
func TestPathsReportArgumentToArgumentHops(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		hops       int
	}{
		{"through_the_receiver", "def run(buffer):\n    buffer.stash(source())\n    sink(buffer)\n", 3, 1},
		{"a_summarized_mutator_is_not_an_assumption", "def run(buffer):\n    buffer.append(source())\n    sink(buffer)\n", 3, 0},
		{"value_flow_has_none", "def run():\n    value = source()\n    sink(value)\n", 3, 0},
		{"result_of_the_call_is_not_a_hop", "def run(buffer):\n    out = buffer.pop(source())\n    sink(out)\n", 3, 0},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if len(result.Paths) == 0 {
				tester.Fatal("no path")
			}
			if hops := len(result.Paths[0].ArgumentFlows); hops != test.hops {
				tester.Fatalf("argument flows=%d want %d", hops, test.hops)
			}
		})
	}
}
