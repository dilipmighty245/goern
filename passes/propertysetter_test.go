//go:build cgo

package passes_test

import (
	"strings"
	"testing"
)

// lastSinkLine is the line of the last sink call in the code.
func lastSinkLine(code string) uint32 {
	lines := strings.Split(code, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "sink(") {
			return uint32(i + 1)
		}
	}
	return 0
}

// holder is a class with a property that has a setter: the setter stores the
// value into a private field and the getter returns it.
const holder = `class Page:
    def __init__(self, url):
        self.url = url
    @property
    def url(self):
        return self._url
    @url.setter
    def url(self, value):
        self._url = value
    def show(self):
        sink(self.url)
`

func TestPropertySettersCarryTheStoredValueIntoTheGetter(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		want       bool
	}{
		{"constructor_store_reaches_the_getter", holder + "def run():\n    Page(source()).show()\n", true},
		{"constant_store_stays_clean", holder + "def run():\n    data = source()\n    Page('constant').show()\n", false},
		{"store_through_a_typed_receiver", holder + "def run():\n    page = Page('constant')\n    page.url = source()\n    sink(page.url)\n", true},
		{"setter_that_ignores_its_value_carries_nothing", strings.Replace(holder, "self._url = value", "self._url = 'constant'", 1) + "def run():\n    Page(source()).show()\n", false},
		{"setter_that_changes_the_value_still_carries_it", strings.Replace(holder, "self._url = value", "self._url = 'http://' + value", 1) + "def run():\n    Page(source()).show()\n", true},
		{"deleter_is_ignored", holder + "    @url.deleter\n    def url(self):\n        del self._url\ndef run():\n    Page(source()).show()\n", true},
		{"store_through_an_untyped_receiver_of_one_family", holder + "def configure(page, value):\n    page.url = value\ndef run():\n    configure(make(), source())\n    Page('constant').show()\n", true},
		{"two_families_leave_an_untyped_store_unlinked", holder + "class Other:\n    @property\n    def url(self):\n        return 0\n    @url.setter\n    def url(self, value):\n        pass\ndef configure(page, value):\n    page.url = value\ndef run():\n    configure(make(), source())\n    Page('constant').show()\n", false},
		// Not modeled: the name keeps the field-based behavior of an unknown member.
		{"extra_definition_of_the_name", holder + "    def url(self):\n        return 1\ndef run():\n    Page(source()).show()\n", true},
		{"setter_with_another_decorator", strings.Replace(holder, "    @url.setter\n", "    @url.setter\n    @validate\n", 1) + "def run():\n    Page(source()).show()\n", true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, lastSinkLine(test.code)))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

// functools.cached_property computes the value with the function on first use, so
// a read sees what the function returns; a store overrides it like a field.
func TestCachedPropertiesReturnTheirFunctionValue(tester *testing.T) {
	const cached = "class Page:\n    def __init__(self, base):\n        self._base = base\n    @cached_property\n    def url(self):\n        return self._base\n    def show(self):\n        sink(self.url)\n"
	for _, test := range []struct {
		name, code string
		want       bool
	}{
		{"read_sees_the_function_value", cached + "def run():\n    Page(source()).show()\n", true},
		{"constant_stays_clean", cached + "def run():\n    data = source()\n    Page('constant').show()\n", false},
		{"dotted_decorator", strings.Replace(cached, "@cached_property", "@functools.cached_property", 1) + "def run():\n    Page(source()).show()\n", true},
		{"override_by_a_store_is_also_seen", cached + "    def force(self, value):\n        self.url = value\ndef run():\n    Page('constant').force(source())\n    Page('constant').show()\n", true},
		{"function_value_still_flows_when_a_store_exists", strings.Replace(cached, "    def show", "    def reset(self):\n        self.url = 'constant'\n    def show", 1) + "def run():\n    Page(source()).show()\n", true},
		{"another_decorator_is_unmodeled", strings.Replace(cached, "@cached_property", "@lru_cache", 1) + "def run():\n    Page(source()).show()\n", false},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeTree(tester, []sourceFile{{"sample.py", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, lastSinkLine(test.code)))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}
