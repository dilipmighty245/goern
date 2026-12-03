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

const handlerSource = `class Handler:
    def send(self, url):
        sink(url)
class Other:
    def send(self, url):
        return 0
`

// registryHead is a class that keeps handlers in a dict field, fills it
// through a method parameter and looks one up by iterating the field. Its
// last line is 18.
const registryHead = handlerSource + `class Registry:
    def __init__(self):
        self.items = OrderedDict()
        self.register("a", Handler())
    def register(self, key, handler):
        self.items[key] = handler
    def lookup(self, url):
        for (key, handler) in self.items.items():
            return handler
    def names(self):
        for key in self.items:
            return key
`

func lastCall(store *graph.Graph, name string) schema.NodeID {
	var result schema.NodeID
	first, end := store.NodeRange(schema.Call)
	for node := first; node < end; node++ {
		if store.String(node, schema.Name) == name {
			result = node
		}
	}
	return result
}

func TestContainerFieldValuesResolveReceivers(tester *testing.T) {
	const sinkLine = 3
	for _, test := range []struct {
		name, body string
		source     uint32
		want       bool
	}{
		{"chained", "def run():\n    data = source()\n    Registry().lookup('x').send(data)\n", 20, true},
		{"through_variable", "def run():\n    data = source()\n    registry = Registry()\n    handler = registry.lookup('x')\n    handler.send(data)\n", 20, true},
		{"keyword_argument", "def run():\n    data = source()\n    registry = Registry()\n    registry.lookup('x').send(url=data)\n", 20, true},
		{"safe_argument", "def run():\n    data = source()\n    Registry().lookup('x').send('constant')\n", 20, false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", registryHead + test.body}})
			if len(callTargets(store, lastCall(store, "send"))) != 1 {
				tester.Fatal("send call is not resolved to exactly one method")
			}
			result := flow(tester, store, find(tester, store, schema.Call, "source", test.source), sinkArgument(tester, store, sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%+v want %v", result, test.want)
			}
		})
	}
}

func TestContainerFieldResolvesTheStoredClassNotAnotherOne(tester *testing.T) {
	code := handlerSource + `class Registry:
    def __init__(self):
        self.items = {}
        self.items["a"] = Other()
    def lookup(self):
        for handler in self.items.values():
            return handler
def run():
    data = source()
    Registry().lookup().send(data)
`
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	targets := callTargets(store, lastCall(store, "send"))
	if len(targets) != 1 || targets[0] != "sample.py:<module>.Other.send" {
		tester.Fatalf("targets=%v", targets)
	}
	if result := flow(tester, store, find(tester, store, schema.Call, "source", 15), sinkArgument(tester, store, 3)); len(result.Paths) != 0 {
		tester.Fatalf("receiver was bound to the wrong class: %+v", result)
	}
}

func TestContainerElementReadsAreTyped(tester *testing.T) {
	for _, test := range []struct{ name, read string }{
		{"index", "self.items['a']"}, {"get", "self.items.get('a')"}, {"pop", "self.items.pop('a')"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			code := handlerSource + "class Registry:\n    def __init__(self):\n        self.items = {}\n        self.items['a'] = Handler()\n" +
				"    def first(self):\n        return " + test.read + "\n" +
				"def run():\n    Registry().first().send(source())\n"
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
			if targets := callTargets(store, lastCall(store, "send")); len(targets) != 1 || targets[0] != "sample.py:<module>.Handler.send" {
				tester.Fatalf("targets=%v", targets)
			}
		})
	}
}

func TestInstanceFieldClassesResolveReceivers(tester *testing.T) {
	service := handlerSource + `class Service:
    def __init__(self):
        self.client = Handler()
    def go(self, url):
        self.client.send(url)
`
	for _, test := range []struct {
		name, body string
		want       bool
	}{
		{"tainted", "def run():\n    data = source()\n    Service().go(data)\n", true},
		{"safe", "def run():\n    data = source()\n    Service().go('constant')\n", false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", service + test.body}})
			if len(callTargets(store, lastCall(store, "send"))) != 1 {
				tester.Fatal("send through a field is not resolved")
			}
			result := flow(tester, store, find(tester, store, schema.Call, "source", 13), sinkArgument(tester, store, 3))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%+v want %v", result, test.want)
			}
		})
	}
}

func TestParametersTakeEveryClassWhenCallersDisagree(tester *testing.T) {
	code := handlerSource + "def use(client=None):\n    client.send(source())\nuse(Handler())\nuse(Other())\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	call := lastCall(store, "send")
	if targets := callTargets(store, call); len(targets) != 2 {
		tester.Fatalf("targets=%v", targets)
	}
	if store.Byte(call, schema.Flags)&passes.UnknownCall != 0 {
		tester.Fatal("a fully resolved call is marked uncertain")
	}
}

func TestParametersTakeTheClassOfEveryAnalyzedCaller(tester *testing.T) {
	for _, test := range []struct {
		name, callers string
		want          bool
	}{
		{"single_class", "use(Handler())\nuse(Handler())\n", true},
		{"keyword_caller", "use(client=Handler())\n", true},
		{"unproven_caller", "use(Handler())\nuse(make())\n", false},
		{"omitted_argument", "use(Handler())\nuse()\n", false},
		{"unresolved_caller_by_name", "use(Handler())\nthing.use(make())\n", false},
		{"no_caller", "", false},
		{"keyword_unpacking_after_the_argument", "use(Handler(), **options)\n", true},
		{"positional_before_an_unpacking", "use(Handler(), *items)\n", true},
		{"keyword_unpacking_may_supply_it", "use(Handler())\nuse(**options)\n", false},
		{"positional_unpacking_shifts_it", "use(Handler())\nuse(*items)\n", false},
		{"keyword_name_beside_an_unpacking", "use(client=Handler(), **options)\n", true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			code := handlerSource + "def use(client=None):\n    client.send(source())\n" + test.callers
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
			targets := callTargets(store, lastCall(store, "send"))
			if test.want != (len(targets) == 1) {
				tester.Fatalf("targets=%v want resolved=%v", targets, test.want)
			}
			if !test.want && store.Byte(lastCall(store, "send"), schema.Flags)&passes.UnknownCall == 0 {
				tester.Fatal("unresolved call is not marked uncertain")
			}
		})
	}
}

// cycleHead has two functions that pass their parameter to each other. The
// parameter client has callers only outside the cycle when it is started from
// the lines that a test appends. The last send is the call under test.
const cycleHead = handlerSource + `def outer(client):
    client.send(source())
    inner(client)
def inner(item):
    outer(item)
`

func TestParameterCyclesAreSolvedFromTheCallsOutsideThem(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       int
	}{
		{"started_by_one_class", cycleHead + "outer(Handler())\n", 1},
		{"started_twice_by_the_same_class", cycleHead + "outer(Handler())\nouter(Handler())\n", 1},
		{"started_by_two_classes", cycleHead + "outer(Handler())\ninner(Other())\n", 2},
		{"started_inside_the_cycle", cycleHead + "inner(Handler())\n", 1},
		{"definitions_in_the_other_order", handlerSource + "def inner(item):\n    outer(item)\n" +
			"def outer(client):\n    client.send(source())\n    inner(client)\nouter(Handler())\n", 1},
		{"direct_recursion", handlerSource + "def walk(node):\n    node.send(source())\n    walk(node)\nwalk(Handler())\n", 1},
		{"method_cycle", handlerSource + "class Walker:\n    def first(self, node):\n        node.send(source())\n" +
			"        self.second(node)\n    def second(self, node):\n        self.first(node)\n" +
			"def run():\n    Walker().first(Handler())\n", 1},
		{"no_call_outside_the_cycle", cycleHead, 0},
		{"unproven_caller", cycleHead + "outer(make())\n", 0},
		{"unproven_caller_of_the_other_function", cycleHead + "outer(Handler())\ninner(make())\n", 0},
		{"unresolved_caller_by_name", cycleHead + "outer(Handler())\nthing.outer(make())\n", 0},
		{"omitted_argument", cycleHead + "outer(Handler())\nouter()\n", 0},
		{"too_many_classes", handlerSource + "class A:\n    pass\nclass B:\n    pass\nclass C:\n    pass\n" +
			"class D:\n    pass\nclass E:\n    pass\nclass F:\n    pass\nclass G:\n    pass\n" +
			"def outer(client):\n    client.send(source())\n    inner(client)\ndef inner(item):\n    outer(item)\n" +
			"outer(Handler())\nouter(Other())\nouter(A())\nouter(B())\nouter(C())\nouter(D())\nouter(E())\nouter(F())\nouter(G())\n", 0},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			call := lastCall(store, "send")
			if targets := callTargets(store, call); len(targets) != test.want {
				tester.Fatalf("targets=%v want %d", targets, test.want)
			}
			if test.want == 0 && store.Byte(call, schema.Flags)&passes.UnknownCall == 0 {
				tester.Fatal("unresolved call is not marked uncertain")
			}
		})
	}
}

func TestContainerElementsTakeEveryStoredClass(tester *testing.T) {
	code := registryHead + "    def more(self):\n        self.register('b', Other())\n" +
		"def run():\n    Registry().lookup('x').send(source())\n"
	store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
	targets := callTargets(store, lastCall(store, "send"))
	sort.Strings(targets)
	want := []string{"sample.py:<module>.Handler.send", "sample.py:<module>.Other.send"}
	if !reflect.DeepEqual(targets, want) {
		tester.Fatalf("targets=%v want %v", targets, want)
	}
}

func TestHeapFactsStayUnresolvedWithoutProof(tester *testing.T) {
	for _, test := range []struct{ name, code string }{
		{"unproven_stored_value", registryHead + "    def more(self):\n        self.register('b', make())\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"unresolved_register_caller", registryHead + "def mount(thing):\n    thing.register('c', make())\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"container_escapes", registryHead + "    def leak(self):\n        keep(self.items)\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"container_aliased", registryHead + "    def alias(self):\n        view = self.items\n        view['b'] = make()\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"container_mutator", registryHead + "    def merge(self, extra):\n        self.items.update(extra)\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"store_through_unknown_receiver", registryHead + "def tamper(obj, value):\n    obj.items = value\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"field_replaced_by_unproven_value", registryHead + "    def reset(self):\n        self.items = build()\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"augmented_field_store", registryHead + "    def grow(self, extra):\n        self.items += extra\n" +
			"def run():\n    Registry().lookup('x').send(source())\n"},
		{"dict_iteration_yields_keys", registryHead + "def run():\n    Registry().names().send(source())\n"},
		{"instance_field_two_classes", handlerSource + "class Service:\n    def __init__(self):\n        self.client = Handler()\n" +
			"    def reset(self):\n        self.client = Other()\n    def go(self, url):\n        self.client.send(url)\n"},
		{"instance_field_unknown_receiver", handlerSource + "class Service:\n    def __init__(self):\n        self.client = Handler()\n" +
			"    def go(self, url):\n        self.client.send(url)\n" +
			"def swap(service, other):\n    service.client = other\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			call := lastCall(store, "send")
			if targets := callTargets(store, call); len(targets) != 0 {
				tester.Fatalf("resolved without proof: %v", targets)
			}
			if store.Byte(call, schema.Flags)&passes.UnknownCall == 0 {
				tester.Fatal("unresolved call is not marked uncertain")
			}
		})
	}
}

func TestRegistryDispatchCrossesModules(tester *testing.T) {
	files := []sourceFile{
		{"pkg/__init__.py", "from .api import fetch\n"},
		{"pkg/adapters.py", "class Adapter:\n    def send(self, url):\n        sink(url)\n"},
		{"pkg/sessions.py", "from .adapters import Adapter\n" +
			"class Session:\n    def __enter__(self):\n        return self\n    def __exit__(self, *args):\n        pass\n" +
			"    def __init__(self):\n        self.adapters = OrderedDict()\n" +
			"        self.mount('https://', Adapter())\n" +
			"    def get_adapter(self, url):\n        for (prefix, adapter) in self.adapters.items():\n" +
			"            if url.startswith(prefix):\n                return adapter\n" +
			"    def mount(self, prefix, adapter):\n        self.adapters[prefix] = adapter\n" +
			"        for key in [k for k in self.adapters if len(k) < len(prefix)]:\n" +
			"            self.adapters[key] = self.adapters.pop(key)\n" +
			"    def request(self, url):\n        adapter = self.get_adapter(url=url)\n        return adapter.send(url)\n"},
		{"pkg/api.py", "from . import sessions\n" +
			"def fetch(url):\n    with sessions.Session() as session:\n        return session.request(url)\n"},
		{"app.py", "import pkg\n" +
			"def tainted():\n    data = source()\n    pkg.fetch(data)\n" +
			"def safe():\n    data = source()\n    pkg.fetch('constant')\n"},
	}
	store, _ := analyzeTree(tester, files)
	adapterCall := lastCall(store, "send")
	if targets := callTargets(store, adapterCall); len(targets) != 1 || targets[0] != "pkg/adapters.py:<module>.Adapter.send" {
		tester.Fatalf("adapter.send targets=%v", targets)
	}
	for _, test := range []struct {
		name   string
		source uint32
		want   bool
	}{{"tainted caller", 3, true}, {"safe caller", 6, false}} {
		result := flow(tester, store, find(tester, store, schema.Call, "source", test.source), sinkArgument(tester, store, 3))
		if (len(result.Paths) > 0) != test.want {
			tester.Fatalf("%s: paths=%+v want %v", test.name, result, test.want)
		}
	}
}
