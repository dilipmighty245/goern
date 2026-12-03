//go:build cgo

package passes_test

import (
	"reflect"
	"sort"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/passes"
)

// twoHandlers defines two unrelated classes that both have a send method. The
// sinks are on lines 3 and 6.
const twoHandlers = `class A:
    def send(self, url):
        sink(url)
class B:
    def send(self, url):
        sink(url)
`

const (
	sendA = "sample.py:<module>.A.send"
	sendB = "sample.py:<module>.B.send"
)

func sortedTargets(store *graph.Graph, call schema.NodeID) []string {
	names := callTargets(store, call)
	sort.Strings(names)
	return names
}

func requireUnresolved(tester *testing.T, store *graph.Graph, call schema.NodeID) {
	tester.Helper()
	if got := sortedTargets(store, call); len(got) != 0 {
		tester.Fatalf("resolved without proof: %v", got)
	}
	if store.Byte(call, schema.Flags)&passes.UnknownCall == 0 {
		tester.Fatal("unresolved call is not marked uncertain")
	}
}

func TestCallsResolveToEveryClassOfAUnion(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       []string
	}{
		{"distinct_methods", twoHandlers + "def run(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = B()\n    obj.send(source())\n",
			[]string{sendA, sendB}},
		{"one_inherited_method", twoHandlers + "class C(A):\n    pass\ndef run(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = C()\n    obj.send(source())\n",
			[]string{sendA}},
		{"returned_union", twoHandlers + "def make(flag):\n    if flag:\n        return A()\n    return B()\ndef run(flag):\n    make(flag).send(source())\n",
			[]string{sendA, sendB}},
		{"parameter_union", twoHandlers + "def use(obj):\n    obj.send(source())\ndef run():\n    use(A())\n    use(B())\n",
			[]string{sendA, sendB}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, test.want) {
				tester.Fatalf("targets=%v want %v", got, test.want)
			}
		})
	}
}

func TestPartialUnionsStayUnresolved(tester *testing.T) {
	for _, test := range []struct{ name, code string }{
		{"unknown_definition", twoHandlers + "def run(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = external()\n    obj.send(source())\n"},
		{"unknown_return", twoHandlers + "def make(flag):\n    if flag:\n        return A()\n    return external()\ndef run(flag):\n    make(flag).send(source())\n"},
		{"unknown_caller", twoHandlers + "def use(obj):\n    obj.send(source())\ndef run():\n    use(A())\n    use(external())\n"},
		{"member_without_the_method", twoHandlers + "class C:\n    pass\ndef run(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = C()\n    obj.send(source())\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			requireUnresolved(tester, store, lastCall(store, "send"))
		})
	}
}

func TestUnionCallsCarryTaintToEveryCandidateAndKeepSafeCallersClean(tester *testing.T) {
	code := twoHandlers + "def tainted(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = B()\n    obj.send(source())\n" +
		"def safe(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = B()\n    source()\n    obj.send('constant')\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	for _, test := range []struct {
		name         string
		source, sink uint32
		want         bool
	}{
		{"tainted_first", 12, 3, true}, {"tainted_second", 12, 6, true},
		{"safe_first", 18, 3, false}, {"safe_second", 18, 6, false},
	} {
		result := flow(tester, store, find(tester, store, schema.Call, "source", test.source), sinkArgument(tester, store, test.sink))
		if (len(result.Paths) > 0) != test.want {
			tester.Fatalf("%s: paths=%+v want %v", test.name, result, test.want)
		}
	}
}

const handlerTable = `HANDLERS = {"a": A, "b": B}
def build(kind):
    cls = HANDLERS[kind]
    return cls()
`

func TestClassValuedDictsResolveConstructedReceivers(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       []string
	}{
		{"index", twoHandlers + handlerTable + "def run():\n    build('a').send(source())\n", []string{sendA, sendB}},
		{"get", twoHandlers + "HANDLERS = {'a': A, 'b': B}\ndef build(kind):\n    cls = HANDLERS.get(kind)\n    return cls()\ndef run():\n    build('a').send(source())\n",
			[]string{sendA, sendB}},
		{"through_a_field", twoHandlers + "TABLE = {'a': A, 'b': B}\nclass Factory:\n    def __init__(self):\n        self.table = TABLE\n" +
			"    def make(self, kind):\n        cls = self.table[kind]\n        return cls('x')\ndef run():\n    Factory().make('a').send(source())\n",
			[]string{sendA, sendB}},
		{"single_class", twoHandlers + "HANDLERS = {'a': A, 'b': A}\ndef build(kind):\n    return HANDLERS[kind]()\ndef run():\n    build('a').send(source())\n",
			[]string{sendA}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, test.want) {
				tester.Fatalf("targets=%v want %v", got, test.want)
			}
		})
	}
}

func TestClassValuedDictsStayUnresolvedWithoutProof(tester *testing.T) {
	run := "def run():\n    build('a').send(source())\n"
	for _, test := range []struct{ name, code string }{
		{"element_store", twoHandlers + handlerTable + "HANDLERS['c'] = B\n" + run},
		{"escapes_to_a_call", twoHandlers + handlerTable + "register(HANDLERS)\n" + run},
		{"value_that_is_no_class", twoHandlers + "HANDLERS = {'a': A, 'b': helper()}\ndef build(kind):\n    return HANDLERS[kind]()\n" + run},
		{"alias_mutated", twoHandlers + handlerTable + "ALIAS = HANDLERS\nALIAS['c'] = B\n" + run},
		{"redefined", twoHandlers + handlerTable + "HANDLERS = external()\n" + run},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			requireUnresolved(tester, store, lastCall(store, "send"))
		})
	}
}

const overridden = `class Base:
    def go(self, url):
        self.send(url)
    def send(self, url):
        return 0
class Child(Base):
    def send(self, url):
        sink(url)
`

func TestSelfCallsReachOverridesInSubclasses(tester *testing.T) {
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", overridden + "def run():\n    Base().go(source())\n"}})
	var call schema.NodeID
	first, end := store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) == "send" {
			call = node
			break
		}
	}
	want := []string{"sample.py:<module>.Base.send", "sample.py:<module>.Child.send"}
	if got := sortedTargets(store, call); !reflect.DeepEqual(got, want) {
		tester.Fatalf("targets=%v want %v", got, want)
	}
	if result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 8)); len(result.Paths) == 0 {
		tester.Fatalf("taint does not reach the override: %+v", result)
	}
}

func TestSelfCallsWithoutAnOverrideKeepOneTarget(tester *testing.T) {
	code := "class Base:\n    def go(self, url):\n        self.send(url)\n    def send(self, url):\n        return 0\n" +
		"class Child(Base):\n    def other(self):\n        return 1\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, []string{"sample.py:<module>.Base.send"}) {
		tester.Fatalf("targets=%v", got)
	}
}

func TestSuperCallsResolveToTheBaseClass(tester *testing.T) {
	code := "class Base:\n    def send(self, url):\n        sink(url)\n" +
		"class Child(Base):\n    def send(self, url):\n        super().send(url)\n        super(Child, self).send(url)\n" +
		"def run():\n    Child().send(source())\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	base, child := 0, 0
	first, end := store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) != "send" {
			continue
		}
		switch got := sortedTargets(store, node); {
		case reflect.DeepEqual(got, []string{"sample.py:<module>.Base.send"}):
			base++
		case reflect.DeepEqual(got, []string{"sample.py:<module>.Child.send"}):
			child++
		}
	}
	if base != 2 || child != 1 {
		tester.Fatalf("base=%d child=%d", base, child)
	}
	if result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, 3)); len(result.Paths) == 0 {
		tester.Fatalf("taint does not pass through super(): %+v", result)
	}
}

func TestSuperCallStaysUnresolvedWhenTheBaseIsExternal(tester *testing.T) {
	code := "class Child(External):\n    def send(self, url):\n        super().send(url)\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	requireUnresolved(tester, store, lastCall(store, "send"))
}

// cacheHead is a user-defined mapping: it is the only holder of the objects
// stored through [], it defines no get of its own and its base is not analyzed.
const cacheHead = twoHandlers + `class Cache(MutableMapping):
    def __init__(self):
        self._data = {}
    def __getitem__(self, key):
        return self._data[key]
    def __setitem__(self, key, value):
        self._data[key] = value
class Manager:
    def __init__(self):
        self.cache = Cache()
    def put(self, key):
        self.cache[key] = A()
    def fetch(self, key):
        return self.cache.get(key)
`

func TestUserDefinedContainersTypeTheirElements(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       []string
	}{
		{"get", cacheHead + "def run():\n    Manager().fetch('k').send(source())\n", []string{sendA}},
		{"subscript", cacheHead + "    def fetch2(self, key):\n        return self.cache[key]\ndef run():\n    Manager().fetch2('k').send(source())\n", []string{sendA}},
		{"two_classes", cacheHead + "    def put2(self, key):\n        self.cache[key] = B()\ndef run():\n    Manager().fetch('k').send(source())\n", []string{sendA, sendB}},
		{"read_only_members", cacheHead + "    def stats(self):\n        return len(self.cache.keys())\ndef run():\n    Manager().fetch('k').send(source())\n", []string{sendA}},
		{"fetched_then_stored_again", cacheHead + "    def touch(self, key):\n        value = self.cache.get(key)\n        self.cache[key] = value\ndef run():\n    Manager().fetch('k').send(source())\n", []string{sendA}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, test.want) {
				tester.Fatalf("targets=%v want %v", got, test.want)
			}
		})
	}
}

func TestUserDefinedContainersStayUnresolvedWithoutProof(tester *testing.T) {
	run := "def run():\n    Manager().fetch('k').send(source())\n"
	for _, test := range []struct{ name, code string }{
		{"escapes_as_a_value", cacheHead + "    def leak(self):\n        return self.cache\n" + run},
		{"unmodeled_mutator", cacheHead + "    def bulk(self, other):\n        self.cache.update(other)\n" + run},
		{"setdefault", cacheHead + "    def fill(self, key):\n        self.cache.setdefault(key, B())\n" + run},
		{"unknown_element", cacheHead + "    def put3(self, key):\n        self.cache[key] = external()\n" + run},
		{"descendant_of_the_container", cacheHead + "class Fancy(Cache):\n    pass\n" + run},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			requireUnresolved(tester, store, lastCall(store, "send"))
		})
	}
}

func TestMultiCandidateCallsAreCountedOnce(tester *testing.T) {
	code := twoHandlers + "def run(flag):\n    if flag:\n        obj = A()\n    else:\n        obj = B()\n    obj.send(source())\n"
	store, report := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	if report.CallEdges != 2 {
		tester.Fatalf("call edges=%d", report.CallEdges)
	}
	if got := store.String(lastCall(store, "send"), schema.MethodFullName); got == sendA || got == sendB {
		tester.Fatalf("method full name %q names one of several candidates", got)
	}
}

// A chained assignment "a = d[k] = A()" gives a the class of the value, and the
// store through d[k] counts as an element of d.
func TestChainedAssignmentsTypeEveryTarget(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       []string
	}{
		{"local_target", twoHandlers + "def run():\n    obj = other = A()\n    obj.send(source())\n", []string{sendA}},
		{"element_target", twoHandlers + "class Holder:\n    def __init__(self):\n        self.items = {}\n" +
			"    def add(self, key):\n        made = self.items[key] = A()\n        return made\n" +
			"    def fetch(self, key):\n        return self.items[key]\n" +
			"def run():\n    Holder().fetch('k').send(source())\n", []string{sendA}},
		{"element_target_two_classes", twoHandlers + "class Holder:\n    def __init__(self):\n        self.items = {}\n" +
			"    def add(self, key):\n        made = self.items[key] = A()\n        return made\n" +
			"    def add2(self, key):\n        self.items[key] = B()\n" +
			"    def fetch(self, key):\n        return self.items[key]\n" +
			"def run():\n    Holder().fetch('k').send(source())\n", []string{sendA, sendB}},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, test.want) {
				tester.Fatalf("targets=%v want %v", got, test.want)
			}
		})
	}
}

// A definition in one arm of an if statement cannot reach a use in another arm,
// so an unprovable value stored there does not hide the receiver's class.
func TestDefinitionsInOtherBranchesDoNotReachTheUse(tester *testing.T) {
	const sendCall = "    value.send(data)\n"
	head := clientSource + "def run(flag, chunked):\n    data = source()\n    value = Client()\n"
	for _, test := range []struct {
		name, body string
		resolved   bool
	}{
		{"other_arm", "    if not chunked:\n    " + sendCall + "    else:\n        value = value.inner\n", true},
		{"elif_arm", "    if flag:\n    " + sendCall + "    elif chunked:\n        value = make()\n", true},
		{"same_arm", "    if flag:\n        value = make()\n    " + sendCall, false},
		{"after_the_branches", "    if flag:\n        pass\n    else:\n        value = make()\n    " + sendCall, false},
		{"inside_a_loop", "    while flag:\n        if not chunked:\n        " + sendCall + "        else:\n            value = make()\n", false},
		{"condition_definition", "    if (value := make()):\n    " + sendCall, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", head + test.body}})
			targets := callTargets(store, lastCall(store, "send"))
			if test.resolved != (len(targets) == 1) {
				tester.Fatalf("targets=%v want resolved=%v", targets, test.resolved)
			}
		})
	}
}
