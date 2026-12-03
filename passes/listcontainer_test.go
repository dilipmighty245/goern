//go:build cgo

package passes_test

import (
	"reflect"
	"testing"
)

// chain keeps handlers in a list field that starts empty. The call under test is
// the last send in each body.
const chainHead = twoHandlers + `class Chain:
    def __init__(self):
        self.items = []
`

func TestListFieldsTypeTheirElements(tester *testing.T) {
	for _, test := range []struct {
		name, body string
		want       []string
	}{
		{"loop_over_the_field", "    def run(self):\n        self.items.append(A())\n        for item in self.items:\n            item.send(source())\n", []string{sendA}},
		{"index_read", "    def run(self):\n        self.items.append(A())\n        self.items[0].send(source())\n", []string{sendA}},
		{"pop_with_and_without_an_index", "    def run(self):\n        self.items.append(A())\n        self.items.pop().send(source())\n", []string{sendA}},
		{"pop_with_an_index", "    def run(self):\n        self.items.append(A())\n        self.items.pop(0).send(source())\n", []string{sendA}},
		{"insert_stores_the_value", "    def run(self):\n        self.items.insert(0, B())\n        for item in self.items:\n            item.send(source())\n", []string{sendB}},
		{"index_store", "    def run(self):\n        self.items[0] = A()\n        for item in self.items:\n            item.send(source())\n", []string{sendA}},
		{"stored_through_a_helper_method", "    def add(self, item):\n        self.items.append(item)\n    def run(self):\n        self.add(A())\n        for item in self.items:\n            item.send(source())\n", []string{sendA}},
		// A store through a receiver of unknown class may or may not hit this list, so
		// its value joins the union instead of being ignored.
		{"store_through_an_unknown_receiver_joins_the_union", "    def run(self, other):\n        self.items.append(A())\n        other.items.append(B())\n        for item in self.items:\n            item.send(source())\n", []string{sendA, sendB}},
		{"slice_read_is_not_an_element", "    def run(self):\n        self.items.append(A())\n        rest = self.items[1:]\n        rest[0].send(source())\n", nil},
		{"two_classes_make_a_union", "    def run(self):\n        self.items.append(A())\n        self.items.append(B())\n        for item in self.items:\n            item.send(source())\n", []string{sendA, sendB}},
		{"stored_by_another_method_of_the_class", "    def fill(self):\n        self.items.append(B())\n    def run(self):\n        for item in self.items:\n            item.send(source())\n", []string{sendB}},
		{"stored_from_outside_through_a_typed_receiver", "def build():\n    chain = Chain()\n    chain.items.append(A())\n    return chain\ndef run():\n    for item in build().items:\n        item.send(source())\n", []string{sendA}},
		{"reads_of_the_container_do_not_escape_it", "    def run(self):\n        self.items.append(A())\n        if self.items:\n            print(len(self.items))\n        for item in self.items:\n            item.send(source())\n", []string{sendA}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", chainHead + test.body}})
			targets := sortedTargets(store, lastCall(store, "send"))
			if !reflect.DeepEqual(targets, test.want) {
				tester.Fatalf("targets=%v want %v", targets, test.want)
			}
		})
	}
}

// Whatever the model cannot prove stays unresolved: an unmodeled mutation, an
// alias, an escape of the container or a stored value that is not an instance.
func TestListFieldsStayUnresolvedWithoutProof(tester *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"helper_with_an_uncalled_parameter", "    def add(self, item):\n        self.items.append(item)\n    def run(self):\n        for item in self.items:\n            item.send(source())\n"},
		{"alias_that_can_mutate_it", "    def run(self):\n        self.items.append(A())\n        alias = self.items\n        alias.append(B())\n        for item in self.items:\n            item.send(source())\n"},
		{"passed_to_a_function", "    def run(self):\n        self.items.append(A())\n        register(self.items)\n        for item in self.items:\n            item.send(source())\n"},
		{"returned", "    def get(self):\n        return self.items\n    def run(self):\n        self.items.append(A())\n        for item in self.items:\n            item.send(source())\n"},
		{"extend", "    def run(self):\n        self.items.append(A())\n        self.items.extend(others())\n        for item in self.items:\n            item.send(source())\n"},
		{"augmented_assignment", "    def run(self):\n        self.items.append(A())\n        self.items += others()\n        for item in self.items:\n            item.send(source())\n"},
		{"stored_value_is_not_an_instance", "    def run(self):\n        self.items.append(make())\n        for item in self.items:\n            item.send(source())\n"},
		{"stored_literal", "    def run(self):\n        self.items.append(A())\n        self.items.append(None)\n        for item in self.items:\n            item.send(source())\n"},
		{"slice_assignment", "    def run(self):\n        self.items.append(A())\n        self.items[1:] = others()\n        for item in self.items:\n            item.send(source())\n"},
		{"field_assigned_a_non_empty_list", "    def run(self):\n        self.items = [A()]\n        for item in self.items:\n            item.send(source())\n"},
		{"field_reassigned_elsewhere", "    def reset(self, value):\n        self.items = value\n    def run(self):\n        self.items.append(A())\n        for item in self.items:\n            item.send(source())\n"},
		{"enumerate_is_not_modeled", "    def run(self):\n        self.items.append(A())\n        for position, item in enumerate(self.items):\n            item.send(source())\n"},
		{"dict_iteration_still_yields_keys", "class Table:\n    def __init__(self):\n        self.entries = {}\n    def put(self, key):\n        self.entries[key] = A()\n    def run(self):\n        for item in self.entries:\n            item.send(source())\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", chainHead + test.body}})
			requireUnresolved(tester, store, lastCall(store, "send"))
		})
	}
}
