//go:build cgo

package passes_test

import "testing"

func reaches(tester *testing.T, code string) (bool, int) {
	tester.Helper()
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, lastSinkLine(code)))
	hops := 0
	if len(result.Paths) > 0 {
		hops = len(result.Paths[0].ArgumentFlows)
	}
	return len(result.Paths) > 0, hops
}

// Joern's DefaultSemantics gives an operator the flows it really has: reading
// table[key] yields what the container holds, not the key; a conditional yields
// its two branches, not its condition.
func TestOperatorsFollowJoernsDefaultSemantics(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       bool
	}{
		{"container_of_an_index_read_flows", "def run():\n    table = source()\n    value = table['k']\n    sink(value)\n", true},
		{"key_of_an_index_read_does_not_flow", "def run(table):\n    value = table[source()]\n    sink(value)\n", false},
		{"condition_of_a_conditional_does_not_flow", "def run():\n    value = 'a' if source() else 'b'\n    sink(value)\n", false},
		{"consequence_of_a_conditional_flows", "def run(flag):\n    value = source() if flag else 'b'\n    sink(value)\n", true},
		{"alternative_of_a_conditional_flows", "def run(flag):\n    value = 'a' if flag else source()\n    sink(value)\n", true},
		{"nested_conditional_keeps_the_rule", "def run(flag):\n    value = 'a' if flag else ('b' if source() else 'c')\n    sink(value)\n", false},
		{"other_operators_still_flow_from_every_operand", "def run():\n    value = 'prefix' + source()\n    sink(value)\n", true},
		{"comparison_still_flows", "def run():\n    value = source() == 'x'\n    sink(value)\n", true},
		{"field_access_flows_from_the_receiver", "def run():\n    box = source()\n    sink(box.item)\n", true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			if got, _ := reaches(tester, test.code); got != test.want {
				tester.Fatalf("reached=%v want %v", got, test.want)
			}
		})
	}
}

// A store into a member of a variable defines that member (Joern's CallCode
// definitions): a later use of the member, or of the variable that contains it,
// sees the stored value; an assignment to the variable replaces it.
func TestMemberStoresDefineThePathsTheyWrite(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       bool
	}{
		{"item_store_reaches_the_container", "def run():\n    data = {}\n    data['k'] = source()\n    sink(data)\n", true},
		{"item_store_reaches_the_same_item", "def run():\n    data = {}\n    data['k'] = source()\n    sink(data['k'])\n", true},
		{"other_item_is_untouched", "def run():\n    data = {}\n    data['k'] = source()\n    sink(data['other'])\n", false},
		{"other_variable_is_untouched", "def run():\n    a = {}\n    b = {}\n    a['k'] = source()\n    sink(b)\n", false},
		// Joern's killIndex drops the attributes of a variable that is bound again but not
		// its subscripts, and so does this.
		{"rebinding_the_variable_drops_its_attributes", "def run(box):\n    box.item = source()\n    box = make()\n    sink(box.item)\n", false},
		{"rebinding_the_variable_keeps_its_subscripts", "def run():\n    data = {}\n    data['k'] = source()\n    data = {}\n    sink(data)\n", true},
		{"storing_the_same_item_again_replaces_it", "def run():\n    data = {}\n    data['k'] = source()\n    data['k'] = 'constant'\n    sink(data['k'])\n", false},
		{"storing_another_item_keeps_the_first", "def run():\n    data = {}\n    data['k'] = source()\n    data['other'] = 'constant'\n    sink(data)\n", true},
		{"attribute_store_reaches_the_attribute", "class Box:\n    def run(self):\n        self.value = source()\n        sink(self.value)\n", true},
		{"attribute_store_reaches_the_object", "class Box:\n    def run(self):\n        self.value = source()\n        sink(self)\n", true},
		{"attribute_store_replaced", "class Box:\n    def run(self):\n        self.value = source()\n        self.value = 'constant'\n        sink(self.value)\n", false},
		{"nested_path_reaches_its_prefix", "def run(a):\n    a.b['k'] = source()\n    sink(a.b)\n", true},
		{"nested_path_reaches_the_root", "def run(a):\n    a.b['k'] = source()\n    sink(a)\n", true},
		{"sibling_path_is_untouched", "def run(a):\n    a.b = source()\n    sink(a.c)\n", false},
		{"augmented_item_store", "def run(data):\n    data['k'] += source()\n    sink(data['k'])\n", true},
		{"store_in_one_branch_joins", "def run(data, flag):\n    if flag:\n        data['k'] = source()\n    sink(data)\n", true},
		{"store_carried_by_a_loop", "def run(data, items):\n    for item in items:\n        sink(data)\n        data['k'] = source()\n", true},
		{"store_after_the_use_does_not_reach_it", "def run(data):\n    sink(data)\n    data['k'] = source()\n", false},
		{"constant_store_adds_nothing", "def run(data):\n    data['k'] = 'constant'\n    source()\n    sink(data)\n", false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			if got, _ := reaches(tester, test.code); got != test.want {
				tester.Fatalf("reached=%v want %v", got, test.want)
			}
		})
	}
}

// A call defines the member paths among its arguments as it defines identifiers:
// container.append(x) defines the container expression self.items.
func TestCallsDefineTheMemberPathsAmongTheirArguments(tester *testing.T) {
	const holder = "class Box:\n    def __init__(self):\n        self.items = []\n"
	for _, test := range []struct {
		name, code string
		want       bool
		hops       int
	}{
		{"append_to_an_attribute", holder + "    def run(self):\n        self.items.append(source())\n        sink(self.items)\n", true, 0},
		{"append_reaches_the_object", holder + "    def run(self):\n        self.items.append(source())\n        sink(self)\n", true, 0},
		{"append_to_a_subscript", "def run(table):\n    table['k'].append(source())\n    sink(table['k'])\n", true, 0},
		{"constant_append_adds_nothing", holder + "    def run(self):\n        self.items.append('constant')\n        source()\n        sink(self.items)\n", false, 0},
		{"unknown_method_keeps_the_assumption", holder + "    def run(self):\n        self.items.frobnicate(source())\n        sink(self.items)\n", true, 1},
		{"resolved_callee_stores_into_the_argument", "def fill(items):\n    items.append(source())\nclass Box:\n    def __init__(self):\n        self.items = []\n    def run(self):\n        fill(self.items)\n        sink(self.items)\n", true, 0},
		{"resolved_callee_that_stores_a_constant", "def fill(items):\n    items.append('constant')\nclass Box:\n    def __init__(self):\n        self.items = []\n    def run(self):\n        source()\n        fill(self.items)\n        sink(self.items)\n", false, 0},
		{"rebinding_the_attribute_replaces_the_container", holder + "    def run(self):\n        self.items.append(source())\n        self.items = []\n        sink(self.items)\n", false, 0},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			got, hops := reaches(tester, test.code)
			if got != test.want || (test.want && hops != test.hops) {
				tester.Fatalf("reached=%v hops=%d want %v/%d", got, hops, test.want, test.hops)
			}
		})
	}
}
