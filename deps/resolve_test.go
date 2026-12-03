package deps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// registry is a stand-in for PyPI and deps.dev. Both services are served from one test server, under the
// paths the real ones use, and every request path is counted.
type registry struct {
	server *httptest.Server
	mutex  sync.Mutex
	hits   map[string]int
}

func newRegistry(tester *testing.T) *registry {
	tester.Helper()
	reg := &registry{hits: map[string]int{}}
	mux := http.NewServeMux()
	serve := func(pattern string, body map[string]string) {
		mux.HandleFunc(pattern, func(writer http.ResponseWriter, request *http.Request) {
			reg.mutex.Lock()
			reg.hits[request.URL.Path]++
			reg.mutex.Unlock()
			text, ok := body[request.URL.Path]
			if !ok {
				http.NotFound(writer, request)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(text))
		})
	}
	serve("/", map[string]string{
		// PyPI release lists.
		"/pypi/web/json":    releaseList("1.0", "2.0", "!3.0"),
		"/pypi/olddep/json": releaseList("1.0"),
		"/pypi/leaf/json":   releaseList("1.0", "1.1", "2.0b1"),
		"/pypi/other/json":  releaseList("0.5"),
		"/pypi/pinned/json": releaseList("1.0"),
		"/pypi/nodeps/json": releaseList("1.0"),
		// PyPI release metadata.
		"/pypi/web/2.0/json":    requiresDist("leaf>=1", "extra-only ; extra == 'x'"),
		"/pypi/olddep/1.0/json": requiresDist("leaf>=1; sys_platform == 'win32'", "other (>=0.1)", "feature-only; extra == 'x'", "viaurl @ https://example.invalid/x.whl", "olddep-ext[x]; python_version < '3'"),
		"/pypi/leaf/1.1/json":   requiresDist(),
		"/pypi/other/0.5/json":  requiresDist("leaf<2"),
		// deps.dev graphs. The graph of "web" 2.0 has one direct and one indirect dependency.
		"/v3/systems/pypi/packages/web/versions/2.0:dependencies": depsDevGraph(
			[]string{"web 2.0 SELF", "middle 1.4 DIRECT", "leaf 1.1 INDIRECT"},
			[][3]string{{"0", "1", ">=1"}, {"1", "2", "<2"}}),
		"/v3/systems/pypi/packages/pinned/versions/1.0:dependencies": depsDevGraph([]string{"pinned 1.0 SELF"}, nil),
		"/v3/systems/pypi/packages/nodeps/versions/1.0:dependencies": `{"error":"could not resolve"}`,
		"/v3/systems/pypi/packages/depsdevonly":                      `{"versions":[{"versionKey":{"version":"4.0"}},{"versionKey":{"version":"5.0"},"isDeprecated":true}]}`,
		"/v3/systems/pypi/packages/depsdevonly/versions/4.0:dependencies": depsDevGraph(
			[]string{"depsdevonly 4.0 SELF", "Leaf_Dep 1.0 DIRECT"}, [][3]string{{"0", "1", ""}}),
	})
	reg.server = httptest.NewServer(mux)
	tester.Cleanup(reg.server.Close)
	return reg
}

func releaseList(versions ...string) string {
	releases := map[string][]map[string]bool{}
	for _, version := range versions {
		yanked := strings.HasPrefix(version, "!")
		releases[strings.TrimPrefix(version, "!")] = []map[string]bool{{"yanked": yanked}}
	}
	data, _ := json.Marshal(map[string]any{"releases": releases})
	return string(data)
}

func requiresDist(lines ...string) string {
	data, _ := json.Marshal(map[string]any{"info": map[string]any{"requires_dist": lines}})
	return string(data)
}

// depsDevGraph builds a response from "name version RELATION" nodes and {from, to, requirement} edges.
func depsDevGraph(nodes []string, edges [][3]string) string {
	type node struct {
		VersionKey map[string]string `json:"versionKey"`
		Relation   string            `json:"relation"`
	}
	var document struct {
		Nodes []node           `json:"nodes"`
		Edges []map[string]any `json:"edges"`
	}
	for _, text := range nodes {
		fields := strings.Fields(text)
		document.Nodes = append(document.Nodes, node{VersionKey: map[string]string{"system": "PYPI", "name": fields[0], "version": fields[1]}, Relation: fields[2]})
	}
	for _, edge := range edges {
		var from, to int
		_, _ = fmt.Sscan(edge[0], &from)
		_, _ = fmt.Sscan(edge[1], &to)
		document.Edges = append(document.Edges, map[string]any{"fromNode": from, "toNode": to, "requirement": edge[2]})
	}
	data, _ := json.Marshal(document)
	return string(data)
}

func (reg *registry) total() int {
	reg.mutex.Lock()
	defer reg.mutex.Unlock()
	sum := 0
	for _, count := range reg.hits {
		sum += count
	}
	return sum
}

func (reg *registry) options() ResolveOptions {
	return ResolveOptions{PyPIURL: reg.server.URL, DepsDevURL: reg.server.URL, RetryDelay: time.Millisecond}
}

func declaredInventory(tester *testing.T, requirements string) Inventory {
	tester.Helper()
	root := writeTree(tester, map[string]string{"requirements.txt": requirements})
	found, err := Discover(root)
	if err != nil {
		tester.Fatal(err)
	}
	return found.Inventory
}

func TestResolveUsesDepsDevGraph(tester *testing.T) {
	reg := newRegistry(tester)
	inventory := declaredInventory(tester, "web>=1,<4\n")
	if !warned(inventory, "no lock file for") {
		tester.Fatalf("setup: expected the no-lock warning: %v", inventory.Warnings)
	}
	resolved := Resolve(context.Background(), inventory, reg.options())

	web := python(tester, resolved, "web")
	expect(tester, web, Direct, "2.0")
	if web.Evidence != Inferred || web.Requested != ">=1,<4" {
		tester.Fatalf("web = %+v", web)
	}
	middle := python(tester, resolved, "middle")
	expect(tester, middle, Transitive, "1.4", "web")
	if middle.Evidence != Inferred || middle.Requested != ">=1" || !strings.Contains(middle.Reason, "deps.dev") {
		tester.Fatalf("middle = %+v", middle)
	}
	expect(tester, python(tester, resolved, "leaf"), Transitive, "1.1", "web", "middle")
	if warned(resolved, "no lock file for") {
		tester.Fatalf("a fully resolved source keeps its no-lock warning: %v", resolved.Warnings)
	}
	if !warned(resolved, "inferred from PyPI and deps.dev metadata") {
		tester.Fatalf("missing the inferred warning: %v", resolved.Warnings)
	}
	for _, entry := range resolved.Entries {
		if entry.Source != "requirements.txt" {
			tester.Errorf("%s source = %q", entry.Artifact, entry.Source)
		}
	}
}

func TestResolveIgnoresYankedAndPicksNewestSatisfying(tester *testing.T) {
	reg := newRegistry(tester)
	resolved := Resolve(context.Background(), declaredInventory(tester, "web\n"), reg.options())
	expect(tester, python(tester, resolved, "web"), Direct, "2.0")
}

func TestResolveExactPinSkipsReleaseListing(tester *testing.T) {
	reg := newRegistry(tester)
	resolved := Resolve(context.Background(), declaredInventory(tester, "pinned==1.0\n"), reg.options())
	expect(tester, python(tester, resolved, "pinned"), Direct, "1.0")
	if reg.hits["/pypi/pinned/json"] != 0 {
		tester.Fatalf("the release list was fetched for an exact pin")
	}
}

func TestResolveFallsBackToPyPIMetadata(tester *testing.T) {
	reg := newRegistry(tester)
	resolved := Resolve(context.Background(), declaredInventory(tester, "olddep==1.0\n"), reg.options())

	expect(tester, python(tester, resolved, "olddep"), Direct, "1.0")
	leaf := python(tester, resolved, "leaf")
	expect(tester, leaf, Transitive, "1.1", "olddep")
	if !strings.Contains(leaf.Reason, "only when sys_platform == 'win32'") || !strings.Contains(leaf.Reason, "PyPI") {
		tester.Fatalf("leaf reason = %q", leaf.Reason)
	}
	expect(tester, python(tester, resolved, "other"), Transitive, "0.5", "olddep")
	if len(resolved.Find("", "feature-only")) != 0 {
		tester.Fatalf("a requirement for an extra that is not installed was followed")
	}
	if len(resolved.Find("", "viaurl")) != 0 {
		tester.Fatalf("a direct reference was followed")
	}
	if !warned(resolved, "olddep", "used PyPI metadata instead") {
		tester.Fatalf("missing the fallback warning: %v", resolved.Warnings)
	}
}

func TestResolveFallbackWarnsAboutUnresolvableRequirements(tester *testing.T) {
	reg := newRegistry(tester)
	graph, err := newResolver(reg.options()).pypiGraph(context.Background(), "olddep", "1.0")
	if err != nil {
		tester.Fatal(err)
	}
	names := map[string]bool{}
	for _, node := range graph.nodes {
		names[node.name] = true
	}
	if names["olddep-ext"] {
		tester.Fatalf("olddep-ext has no PyPI release and must not be a node: %v", names)
	}
	if !warned(Inventory{Warnings: graph.warnings}, "olddep-ext") {
		tester.Fatalf("an unresolvable requirement should warn: %v", graph.warnings)
	}
}

func TestResolveListsReleasesFromDepsDevWhenPyPIDoesNotKnowThePackage(tester *testing.T) {
	reg := newRegistry(tester)
	resolved := Resolve(context.Background(), declaredInventory(tester, "depsdevonly>=1\n"), reg.options())
	expect(tester, python(tester, resolved, "depsdevonly"), Direct, "4.0")
	expect(tester, python(tester, resolved, "leaf-dep"), Transitive, "1.0", "depsdevonly")
}

func TestResolveKeepsUnresolvablePackagesDeclared(tester *testing.T) {
	reg := newRegistry(tester)
	inventory := declaredInventory(tester, "web\nprivate-thing>=1\n")
	resolved := Resolve(context.Background(), inventory, reg.options())

	expect(tester, python(tester, resolved, "web"), Direct, "2.0")
	private := python(tester, resolved, "private-thing")
	if private.Evidence != Declared || private.Resolved != "" {
		tester.Fatalf("private-thing = %+v", private)
	}
	if !warned(resolved, "private-thing", "not resolved") {
		tester.Fatalf("missing the unresolved warning: %v", resolved.Warnings)
	}
	if !warned(resolved, "no lock file for") {
		tester.Fatalf("a source with an unresolved package keeps its no-lock warning: %v", resolved.Warnings)
	}
}

func TestResolveReportsReleaseWithNoGraph(tester *testing.T) {
	reg := newRegistry(tester)
	resolved := Resolve(context.Background(), declaredInventory(tester, "nodeps==1.0\n"), reg.options())
	if python(tester, resolved, "nodeps").Evidence != Declared {
		tester.Fatalf("nodeps should stay declared: %+v", resolved.Entries)
	}
	if !warned(resolved, "nodeps", "not resolved") {
		tester.Fatalf("missing warning: %v", resolved.Warnings)
	}
}

func TestResolveExcludesAndSkipsDirectReferences(tester *testing.T) {
	reg := newRegistry(tester)
	inventory := declaredInventory(tester, "web\nCorp_Internal>=1\nlocal-lib @ git+https://example.invalid/lib.git\n")
	options := reg.options()
	options.Exclude = []string{"corp.internal"}
	before := reg.total()
	resolved := Resolve(context.Background(), inventory, options)

	for _, name := range []string{"corp-internal", "local-lib"} {
		entry := python(tester, resolved, name)
		if entry.Evidence != Declared {
			tester.Errorf("%s = %+v", name, entry)
		}
	}
	if !warned(resolved, "corp-internal", "excluded") || !warned(resolved, "local-lib", "direct reference") {
		tester.Fatalf("warnings = %v", resolved.Warnings)
	}
	for path := range reg.hits {
		if strings.Contains(path, "corp") || strings.Contains(path, "local") {
			tester.Errorf("a skipped package was sent to the registry: %s", path)
		}
	}
	if reg.total() == before {
		tester.Fatal("web was not looked up")
	}
}

func TestResolveKeepsLockFileWarningWhileAPackageStaysDeclared(tester *testing.T) {
	reg := newRegistry(tester)
	options := reg.options()
	options.Exclude = []string{"corp-internal"}
	mixed := Resolve(context.Background(), declaredInventory(tester, "web\ncorp-internal\n"), options)
	if !warned(mixed, "requirements.txt", "no lock file") {
		tester.Fatalf("the no-lock-file warning must stay while a package is unresolved: %v", mixed.Warnings)
	}
	full := Resolve(context.Background(), declaredInventory(tester, "web\n"), reg.options())
	if warned(full, "requirements.txt", "no lock file") {
		tester.Fatalf("a fully resolved source must drop the warning: %v", full.Warnings)
	}
}

func TestResolveLeavesLockedAndResolvedEntriesAlone(tester *testing.T) {
	reg := newRegistry(tester)
	locked := pythonEntry("web", "", "1.0", "main", Direct, Locked, nil, "lock")
	locked.Source = "uv.lock"
	maven := Entry{Group: "org.example", Artifact: "lib", Requested: "1.0", Resolved: "1.0", Relationship: Direct, Evidence: Resolved, Source: "build.gradle", Path: []string{}}
	input := Merge(Inventory{Entries: []Entry{locked, maven}})
	before := reg.total()
	resolved := Resolve(context.Background(), input, reg.options())
	if !reflect.DeepEqual(resolved.Entries, input.Entries) {
		tester.Fatalf("entries changed:\n%+v\n%+v", resolved.Entries, input.Entries)
	}
	if reg.total() != before {
		tester.Fatal("the network was used with nothing to resolve")
	}
}

func TestResolveOutputIsDeterministic(tester *testing.T) {
	reg := newRegistry(tester)
	inventory := declaredInventory(tester, "web\nolddep==1.0\ndepsdevonly\npinned==1.0\n")
	first, _ := json.Marshal(Resolve(context.Background(), inventory, reg.options()))
	for run := 0; run < 5; run++ {
		again, _ := json.Marshal(Resolve(context.Background(), inventory, reg.options()))
		if string(first) != string(again) {
			tester.Fatalf("run %d differs:\n%s\n%s", run, first, again)
		}
	}
}

func TestResolveRequestBudget(tester *testing.T) {
	reg := newRegistry(tester)
	options := reg.options()
	options.MaxRequests = 1
	resolved := Resolve(context.Background(), declaredInventory(tester, "web\n"), options)
	if reg.total() > 1 {
		tester.Fatalf("made %d requests with a budget of 1", reg.total())
	}
	if python(tester, resolved, "web").Evidence != Declared || !warned(resolved, "web", "budget") {
		tester.Fatalf("web should stay declared with a budget warning: %v", resolved.Warnings)
	}
}

func TestResolveCacheAvoidsSecondRequest(tester *testing.T) {
	reg := newRegistry(tester)
	options := reg.options()
	options.CacheDir = tester.TempDir()
	inventory := declaredInventory(tester, "web\nnodeps==1.0\n")
	first := Resolve(context.Background(), inventory, options)
	used := reg.total()
	if used == 0 {
		tester.Fatal("first run used no requests")
	}
	second := Resolve(context.Background(), inventory, options)
	if reg.total() != used {
		tester.Fatalf("second run made %d more requests", reg.total()-used)
	}
	firstData, _ := json.Marshal(first)
	secondData, _ := json.Marshal(second)
	if string(firstData) != string(secondData) {
		tester.Fatalf("cached run differs:\n%s\n%s", firstData, secondData)
	}
}

func TestResolveExpiredCacheIsRefetched(tester *testing.T) {
	reg := newRegistry(tester)
	options := reg.options()
	options.CacheDir = tester.TempDir()
	options.CacheTTL = time.Nanosecond
	inventory := declaredInventory(tester, "pinned==1.0\n")
	Resolve(context.Background(), inventory, options)
	used := reg.total()
	time.Sleep(5 * time.Millisecond)
	Resolve(context.Background(), inventory, options)
	if reg.total() == used {
		tester.Fatal("an expired cache entry was used")
	}
}

func TestResolveRetriesServerErrors(tester *testing.T) {
	var mutex sync.Mutex
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mutex.Lock()
		attempts++
		current := attempts
		mutex.Unlock()
		if current < 3 {
			http.Error(writer, "busy", http.StatusServiceUnavailable)
			return
		}
		_, _ = writer.Write([]byte(depsDevGraph([]string{"flaky 1.0 SELF"}, nil)))
	}))
	tester.Cleanup(server.Close)
	options := ResolveOptions{PyPIURL: server.URL, DepsDevURL: server.URL, RetryDelay: time.Millisecond}
	resolved := Resolve(context.Background(), declaredInventory(tester, "flaky==1.0\n"), options)
	if python(tester, resolved, "flaky").Evidence != Inferred {
		tester.Fatalf("flaky should resolve after retries: %v", resolved.Warnings)
	}
}

func TestResolveUnreachableRegistryKeepsDeclared(tester *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	url := server.URL
	server.Close()
	options := ResolveOptions{PyPIURL: url, DepsDevURL: url, RetryDelay: time.Millisecond}
	resolved := Resolve(context.Background(), declaredInventory(tester, "web\n"), options)
	if python(tester, resolved, "web").Evidence != Declared || !warned(resolved, "web", "not resolved") {
		tester.Fatalf("unexpected result: %+v %v", resolved.Entries, resolved.Warnings)
	}
}

func TestResolveCancelledContext(tester *testing.T) {
	reg := newRegistry(tester)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	resolved := Resolve(ctx, declaredInventory(tester, "web\n"), reg.options())
	if python(tester, resolved, "web").Evidence != Declared {
		tester.Fatalf("web should stay declared: %+v", resolved.Entries)
	}
}

func TestParseDistRequirement(tester *testing.T) {
	cases := []struct {
		text       string
		name, spec string
		marker     string
		extras     []string
		wantOK     bool
	}{
		{text: "Foo.Bar>=1.0,<2 ; python_version >= '3.8'", name: "foo-bar", spec: ">=1.0,<2", marker: "python_version >= '3.8'", wantOK: true},
		{text: "pkg[a,B_c] (>=1)", name: "pkg", spec: ">=1", extras: []string{"a", "b-c"}, wantOK: true},
		{text: "bare", name: "bare", wantOK: true},
		{text: "url @ https://example.invalid/x.whl", wantOK: false},
		{text: "weird===1.0", name: "weird", spec: "===1.0", wantOK: true},
		{text: "not a requirement", wantOK: false},
	}
	for _, test := range cases {
		got, ok := parseDistRequirement(test.text)
		if ok != test.wantOK {
			tester.Errorf("%q ok = %v", test.text, ok)
			continue
		}
		if !ok {
			continue
		}
		if got.name != test.name || got.spec != test.spec || got.marker != test.marker || !reflect.DeepEqual(got.extras, test.extras) {
			tester.Errorf("%q = %+v", test.text, got)
		}
	}
}

func TestDistRequirementExtraMarkers(tester *testing.T) {
	requirement, _ := parseDistRequirement(`dep ; extra == "security" or extra == 'tls'`)
	if requirement.appliesTo(nil) || requirement.appliesTo([]string{"other"}) {
		tester.Error("an extra requirement applied without its extra")
	}
	if !requirement.appliesTo([]string{"tls"}) {
		tester.Error("an extra requirement ignored its extra")
	}
	if requirement.condition() != "" {
		tester.Errorf("condition = %q", requirement.condition())
	}
	plain, _ := parseDistRequirement(`dep ; sys_platform == "win32"`)
	if !plain.appliesTo(nil) || plain.condition() != `sys_platform == "win32"` {
		tester.Errorf("plain marker = %+v", plain)
	}
}
