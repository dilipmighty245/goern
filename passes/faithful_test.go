//go:build cgo

package passes_test

import (
	"reflect"
	"strings"
	"testing"
)

// mapping builds a user-defined container around one dict attribute. The class
// body is the part that varies; Manager is the only holder and stores an A.
func mapping(bases, body string) string {
	return twoHandlers + helpers + "class Cache" + bases + ":\n" + body +
		"class Manager:\n    def __init__(self):\n        self.cache = Cache()\n    def put(self, key):\n        self.cache[key] = A()\n" +
		"    def fetch(self, key):\n        return self.cache.get(key)\n" +
		"def run():\n    Manager().fetch('k').send(source())\n"
}

// helpers are module functions that a container class may hand its container to.
const helpers = "def inner_values(d):\n    return iter(d.values())\n" +
	"def outer_values(d):\n    return inner_values(d)\n" +
	"def stash(d):\n    d['x'] = B()\n    return d\n" +
	"STORE = []\n" + "def keep(d):\n    STORE.append(d)\n    return 0\n"

const faithfulBody = "    def __init__(self):\n        self._data = {}\n" +
	"    def __getitem__(self, key):\n        return self._data[key]\n" +
	"    def __setitem__(self, key, value):\n        self._data[key] = value\n"

// A mapping is only trusted when its own code is checked: __setitem__ stores the
// value it is given, __getitem__ returns what the container holds, nothing else
// writes elements, the base class adds no bypass and the container starts empty.
func TestFaithfulUserContainersStayTyped(tester *testing.T) {
	for _, test := range []struct{ name, bases, body string }{
		{"plain_dict_attribute", "(MutableMapping)", faithfulBody},
		{"no_base_class", "", faithfulBody},
		{"other_collection_bases", "(Mapping, Sized)", faithfulBody},
		{"container_built_by_a_no_argument_call", "(MutableMapping)", "    ContainerCls = OrderedDict\n    def __init__(self):\n        self._data = self.ContainerCls()\n" +
			"    def __getitem__(self, key):\n        return self._data[key]\n    def __setitem__(self, key, value):\n        self._data[key] = value\n"},
		{"least_recently_used_pattern", "(MutableMapping)", "    def __init__(self, maxsize=10):\n        self._maxsize = maxsize\n        self._data = OrderedDict()\n        self.lock = RLock()\n" +
			"    def __getitem__(self, key):\n        with self.lock:\n            item = self._data.pop(key)\n            self._data[key] = item\n            return item\n" +
			"    def __setitem__(self, key, value):\n        evicted = None\n        with self.lock:\n            evicted = self._data.get(key, None)\n            self._data[key] = value\n" +
			"            if len(self._data) > self._maxsize:\n                _key, evicted = self._data.popitem(last=False)\n" +
			"    def __delitem__(self, key):\n        with self.lock:\n            self._data.pop(key)\n" +
			"    def __len__(self):\n        return len(self._data)\n    def __iter__(self):\n        return iter(self._data)\n"},
		{"container_passed_to_an_analyzed_read_only_function", "(MutableMapping)", faithfulBody + "    def values(self):\n        return list(inner_values(self._data))\n"},
		{"read_only_through_two_functions", "(MutableMapping)", faithfulBody + "    def values(self):\n        return list(outer_values(self._data))\n"},
		{"read_only_helpers", "(MutableMapping)", faithfulBody + "    def clear(self):\n        self._data.clear()\n    def names(self):\n        return list(self._data.keys())\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", mapping(test.bases, test.body)}})
			if got := sortedTargets(store, lastCall(store, "send")); !reflect.DeepEqual(got, []string{sendA}) {
				tester.Fatalf("targets=%v want [%s]", got, sendA)
			}
		})
	}
}

func TestUnfaithfulUserContainersStayUnresolved(tester *testing.T) {
	for _, test := range []struct{ name, bases, body string }{
		{"getitem_returns_a_default", "(MutableMapping)", strings.Replace(faithfulBody, "return self._data[key]", "return self._data.get(key, B())", 1)},
		{"getitem_returns_a_transformed_value", "(MutableMapping)", strings.Replace(faithfulBody, "return self._data[key]", "return wrap(self._data[key])", 1)},
		{"getitem_returns_something_else", "(MutableMapping)", strings.Replace(faithfulBody, "return self._data[key]", "return B()", 1)},
		{"setitem_stores_a_transformed_value", "(MutableMapping)", strings.Replace(faithfulBody, "self._data[key] = value", "self._data[key] = wrap(value)", 1)},
		{"setitem_stores_something_else", "(MutableMapping)", strings.Replace(faithfulBody, "self._data[key] = value", "self._data[key] = B()", 1)},
		{"setitem_stores_into_another_attribute", "(MutableMapping)", "    def __init__(self):\n        self._data = {}\n        self._more = {}\n" +
			"    def __getitem__(self, key):\n        return self._data[key]\n    def __setitem__(self, key, value):\n        self._more[key] = value\n"},
		{"another_method_stores_an_element", "(MutableMapping)", faithfulBody + "    def seed(self):\n        self._data['x'] = B()\n"},
		{"another_method_stores_a_parameter", "(MutableMapping)", faithfulBody + "    def seed(self, value):\n        self._data['x'] = value\n"},
		{"base_class_is_a_dict", "(dict)", faithfulBody},
		{"base_class_is_unknown", "(Foreign)", faithfulBody},
		{"container_starts_non_empty", "(MutableMapping)", strings.Replace(faithfulBody, "self._data = {}", "self._data = {'x': B()}", 1)},
		{"container_comes_from_a_parameter", "(MutableMapping)", strings.Replace(strings.Replace(faithfulBody, "def __init__(self):", "def __init__(self, start=None):", 1), "self._data = {}", "self._data = start", 1)},
		{"container_has_a_default_factory", "(MutableMapping)", strings.Replace(faithfulBody, "self._data = {}", "self._data = defaultdict(B)", 1)},
		{"container_is_reassigned_outside_init", "(MutableMapping)", faithfulBody + "    def reset(self):\n        self._data = {'x': B()}\n"},
		{"container_escapes", "(MutableMapping)", faithfulBody + "    def raw(self):\n        return self._data\n"},
		{"container_passed_to_an_unresolved_function", "(MutableMapping)", faithfulBody + "    def values(self):\n        return list(external_values(self._data))\n"},
		{"container_passed_to_a_function_that_stores_into_it", "(MutableMapping)", faithfulBody + "    def values(self):\n        return stash(self._data)\n"},
		{"container_passed_to_a_function_that_aliases_it", "(MutableMapping)", faithfulBody + "    def values(self):\n        return keep(self._data)\n"},
		{"container_updated_in_bulk", "(MutableMapping)", faithfulBody + "    def bulk(self, other):\n        self._data.update(other)\n"},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", mapping(test.bases, test.body)}})
			requireUnresolved(tester, store, lastCall(store, "send"))
		})
	}
	tester.Run("container_written_from_outside_the_class", func(tester *testing.T) {
		code := strings.Replace(mapping("(MutableMapping)", faithfulBody), "    def fetch(self", "    def poke(self):\n        self.cache._data['x'] = B()\n    def fetch(self", 1)
		store, _ := analyzeTree(tester, []sourceFile{{"sample.py", code}})
		requireUnresolved(tester, store, lastCall(store, "send"))
	})
}
