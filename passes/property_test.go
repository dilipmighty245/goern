//go:build cgo

package passes_test

import "testing"

// pageHead stores a value in a plain field and exposes it through a property.
// The sink reads the property on line 8.
const pageHead = `class Page:
    def __init__(self, url):
        self._url = url
    @property
    def url(self):
        return self._url
    def show(self):
        sink(self.url)
`

func TestPropertyReadsReceiveTheGetterReturnValue(tester *testing.T) {
	for _, test := range []struct {
		name, code string
		sinkLine   uint32
		want       bool
	}{
		{"through_a_stored_field", pageHead + "def run():\n    Page(source()).show()\n", 8, true},
		{"constant_stays_clean", pageHead + "def run():\n    data = source()\n    Page('constant').show()\n", 8, false},
		{"computed_in_the_getter", "class Page:\n    def __init__(self, base):\n        self._base = base\n" +
			"    @property\n    def url(self):\n        return 'http://' + self._base\n" +
			"def run(page):\n    sink(page.url)\ndef start():\n    run(Page(source()))\n", 8, true},
		{"read_through_a_typed_receiver", pageHead + "def run():\n    page = Page(source())\n    sink(page.url)\n", 11, true},
		{"read_through_an_untyped_receiver_with_one_family", pageHead + "def peek(obj):\n    sink(obj.url)\n" +
			"def run():\n    Page(source())\n", 10, true},
		{"getter_without_a_return_value", "class Page:\n    @property\n    def url(self):\n        return\n" +
			"def run():\n    page = Page()\n    source()\n    sink(page.url)\n", 8, false},
		{"inherited_getter", pageHead + "class Child(Page):\n    pass\ndef run():\n    sink(Child(source()).url)\n", 12, true},
		{"overridden_getter_links_the_override", pageHead + "class Child(Page):\n    @property\n    def url(self):\n" +
			"        return source()\n" +
			"def run():\n    sink(Child().url)\n", 14, true},
		{"unrelated_class_with_the_same_property", pageHead + "class Other:\n    @property\n    def url(self):\n" +
			"        return 'constant'\n" +
			"def run():\n    data = source()\n    sink(Other().url)\n", 15, false},
		{"two_families_leave_untyped_reads_unlinked", pageHead + "class Other:\n    @property\n    def url(self):\n" +
			"        return source()\n" +
			"def peek(obj):\n    sink(obj.url)\n", 14, false},
		{"setter_and_getter_are_both_modeled", pageHead + "    @url.setter\n    def url(self, value):\n        self._url = value\n" +
			"def run():\n    Page(source()).show()\n", 8, true},
		{"other_decorators_are_unmodeled", "class Page:\n    def __init__(self, url):\n        self._url = url\n" +
			"    @lru_cache\n    def url(self):\n        return self._url\n" +
			"    def show(self):\n        sink(self.url)\ndef run():\n    Page(source()).show()\n", 8, false},
		{"a_stored_field_of_the_same_name_wins", pageHead + "    def reset(self, value):\n        self.url = value\n" +
			"def run():\n    page = Page('constant')\n    source()\n    page.show()\n", 8, false},
		{"a_method_of_the_same_name_in_a_related_class", pageHead + "class Child(Page):\n    def url(self):\n        return 1\n" +
			"def run():\n    sink(Child(source()).url)\n", 13, false},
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
