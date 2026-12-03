//go:build cgo

package passes_test

import (
	"reflect"
	"testing"
)

// The receiver of the last send is a local variable with several definitions.
// Only the definitions that can reach that use may give it a class.
func TestDispatchFollowsTheDefinitionsThatReachTheUse(tester *testing.T) {
	for _, test := range []struct {
		name, body string
		want       []string
	}{
		{"later_definition_replaces_the_earlier", "def run():\n    conn = A()\n    conn = B()\n    conn.send(source())\n", []string{sendB}},
		{"use_before_the_later_definition", "def run():\n    conn = A()\n    conn.send(source())\n    conn = B()\n", []string{sendA}},
		{"unprovable_definition_that_is_killed", "def run():\n    conn = make()\n    conn = A()\n    conn.send(source())\n", []string{sendA}},
		{"definition_in_one_branch_joins", "def run(flag):\n    conn = A()\n    if flag:\n        conn = B()\n    conn.send(source())\n", []string{sendA, sendB}},
		{"both_branches_redefine", "def run(flag):\n    conn = A()\n    if flag:\n        conn = B()\n    else:\n        conn = B()\n    conn.send(source())\n", []string{sendB}},
		{"loop_carries_the_later_definition", "def run(items):\n    conn = A()\n    for item in items:\n        conn.send(source())\n        conn = B()\n", []string{sendA, sendB}},
		{"redefinition_before_the_loop_use", "def run(items):\n    conn = A()\n    for item in items:\n        conn = B()\n        conn.send(source())\n", []string{sendB}},
		{"zero_iterations_keep_the_earlier", "def run(items):\n    conn = A()\n    for item in items:\n        conn = B()\n    conn.send(source())\n", []string{sendA, sendB}},
		{"try_body_definition_may_not_happen", "def run():\n    conn = A()\n    try:\n        conn = B()\n        risky()\n    except Exception:\n        pass\n    conn.send(source())\n", []string{sendA, sendB}},
		{"handler_sees_both", "def run():\n    conn = A()\n    try:\n        conn = B()\n        risky()\n    except Exception:\n        conn.send(source())\n", []string{sendA, sendB}},
		{"break_keeps_the_earlier", "def run(flag):\n    conn = A()\n    while flag:\n        conn = B()\n        break\n    conn.send(source())\n", []string{sendA, sendB}},
		// Constructs whose control flow the CFG does not model faithfully never
		// narrow the answer.
		{"finally_after_an_early_return", "def run(flag):\n    conn = A()\n    try:\n        if flag:\n            return 0\n        conn = B()\n    finally:\n        conn.send(source())\n", []string{sendA, sendB}},
		{"with_may_swallow_the_exception", "def run():\n    conn = A()\n    with suppress(Exception):\n        conn = B()\n        risky()\n    conn.send(source())\n", []string{sendA, sendB}},
		{"match_arms_are_alternatives", "def run(value):\n    conn = A()\n    match value:\n        case 1:\n            conn = B()\n    conn.send(source())\n", []string{sendA, sendB}},
		{"definition_in_a_nested_function", "def run():\n    conn = A()\n    def swap():\n        nonlocal conn\n        conn = B()\n    swap()\n    conn.send(source())\n", []string{sendA, sendB}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", twoHandlers + test.body}})
			if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, test.want) {
				tester.Fatalf("targets=%v want %v", got, test.want)
			}
		})
	}
}
