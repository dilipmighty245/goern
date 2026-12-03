package deps

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Resolution works out the transitive dependencies of Python packages that a manifest only declares.
// It never downloads a package, runs a build tool or executes package code. It reads two kinds of
// metadata: the release list and the declared requirements of a release from PyPI, and a resolved
// dependency graph for an exact release from deps.dev. Only package names and versions leave the machine.
// The result is an estimate, so every entry it adds has the evidence Inferred.

const (
	// DefaultPyPIURL is the PyPI JSON API host.
	DefaultPyPIURL = "https://pypi.org"
	// DefaultDepsDevURL is the deps.dev API host.
	DefaultDepsDevURL = "https://api.deps.dev"

	maxResponseBytes = 32 << 20
	retryAttempts    = 3
)

// ResolveOptions configure Resolve. The zero value works against the public hosts without a cache.
type ResolveOptions struct {
	// PyPIURL and DepsDevURL replace the public hosts, for a mirror or a test server.
	PyPIURL, DepsDevURL string
	Client              *http.Client
	// CacheDir keeps responses between runs. Empty disables the cache.
	CacheDir string
	// CacheTTL is how long a cached response stays valid. Zero means 24 hours.
	CacheTTL time.Duration
	// Exclude lists package names that are never looked up, for example private packages.
	Exclude []string
	// MaxRequests bounds the network requests of one Resolve call. Zero means 3000.
	MaxRequests int
	// MaxPackages bounds the packages the PyPI fallback adds for one direct dependency. Zero means 500.
	MaxPackages int
	// Concurrency is the number of direct dependencies resolved at once. Zero means 6.
	Concurrency int
	// Boms are bills of materials that apply to every Maven and Gradle dependency, in addition to those the
	// build files name. They are consulted first.
	Boms []Bom
	// NetworkLog, when set, receives one line for every request that leaves the machine (and every answer
	// served from the cache instead): the time, source, status, size, duration and URL. Nothing else is logged.
	NetworkLog io.Writer
	// RetryDelay is the pause before the first retry, doubled for each further one. Zero means 500ms.
	RetryDelay time.Duration
}

func (options ResolveOptions) withDefaults() ResolveOptions {
	if options.PyPIURL == "" {
		options.PyPIURL = DefaultPyPIURL
	}
	if options.DepsDevURL == "" {
		options.DepsDevURL = DefaultDepsDevURL
	}
	options.PyPIURL = strings.TrimRight(options.PyPIURL, "/")
	options.DepsDevURL = strings.TrimRight(options.DepsDevURL, "/")
	if options.Client == nil {
		options.Client = &http.Client{Timeout: 30 * time.Second}
	}
	if options.CacheTTL <= 0 {
		options.CacheTTL = 24 * time.Hour
	}
	if options.MaxRequests <= 0 {
		options.MaxRequests = 3000
	}
	if options.MaxPackages <= 0 {
		options.MaxPackages = 500
	}
	if options.Concurrency <= 0 {
		options.Concurrency = 6
	}
	if options.RetryDelay <= 0 {
		options.RetryDelay = 500 * time.Millisecond
	}
	return options
}

var (
	errRequestBudget = errors.New("request budget exhausted")
	errTooLarge      = errors.New("response is too large")
)

type memoEntry struct {
	once   sync.Once
	body   []byte
	status int
	err    error
}

type resolver struct {
	options  ResolveOptions
	requests atomic.Int64
	mutex    sync.Mutex
	memo     map[string]*memoEntry
	boms     map[string]*bomTable
	logMutex sync.Mutex
}

// logNetwork records one request or cache hit in the network log. The URLs hold only package names and
// versions.
func (res *resolver) logNetwork(source string, status int, size int, elapsed time.Duration, target string, err error) {
	if res.options.NetworkLog == nil {
		return
	}
	outcome := fmt.Sprintf("HTTP %d", status)
	if err != nil {
		outcome = "error: " + err.Error()
	}
	res.logMutex.Lock()
	defer res.logMutex.Unlock()
	fmt.Fprintf(res.options.NetworkLog, "%s %-7s GET %s [%s, %d bytes, %s]\n",
		time.Now().UTC().Format("15:04:05.000"), source, target, outcome, size, elapsed.Round(time.Millisecond))
}

func newResolver(options ResolveOptions) *resolver {
	return &resolver{options: options.withDefaults(), memo: map[string]*memoEntry{}, boms: map[string]*bomTable{}}
}

// fetch returns the body and status of a GET. Statuses other than 200 and 404 are errors. Each URL is
// requested once per resolver, however many goroutines ask for it.
func (res *resolver) fetch(ctx context.Context, target string) ([]byte, int, error) {
	res.mutex.Lock()
	entry := res.memo[target]
	if entry == nil {
		entry = &memoEntry{}
		res.memo[target] = entry
	}
	res.mutex.Unlock()
	entry.once.Do(func() { entry.body, entry.status, entry.err = res.fetchUncached(ctx, target) })
	return entry.body, entry.status, entry.err
}

func (res *resolver) fetchUncached(ctx context.Context, target string) ([]byte, int, error) {
	if body, status, ok := res.cacheRead(target); ok {
		res.logNetwork("cache", status, len(body), 0, target, nil)
		return body, status, nil
	}
	var lastErr error
	for attempt := 0; attempt < retryAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-time.After(res.options.RetryDelay << (attempt - 1)):
			}
		}
		if res.requests.Add(1) > int64(res.options.MaxRequests) {
			return nil, 0, errRequestBudget
		}
		started := time.Now()
		body, status, err := res.get(ctx, target)
		res.logNetwork("network", status, len(body), time.Since(started), target, err)
		switch {
		case err != nil && errors.Is(err, errTooLarge):
			return nil, 0, err
		case err != nil:
			lastErr = err
		case status == http.StatusOK || status == http.StatusNotFound:
			res.cacheWrite(target, body, status)
			return body, status, nil
		case status == http.StatusTooManyRequests || status >= 500:
			lastErr = fmt.Errorf("HTTP %d from %s", status, target)
		default:
			return nil, status, fmt.Errorf("HTTP %d from %s", status, target)
		}
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
	}
	return nil, 0, lastErr
}

func (res *resolver) get(ctx context.Context, target string) ([]byte, int, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "goern-deps")
	response, err := res.options.Client.Do(request)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(body) > maxResponseBytes {
		return nil, 0, fmt.Errorf("%w: more than %d bytes from %s", errTooLarge, maxResponseBytes, target)
	}
	return body, response.StatusCode, nil
}

type cacheRecord struct {
	Status int    `json:"status"`
	Body   []byte `json:"body"`
}

func (res *resolver) cachePath(target string) string {
	sum := sha256.Sum256([]byte(target))
	return filepath.Join(res.options.CacheDir, hex.EncodeToString(sum[:])+".json")
}

func (res *resolver) cacheRead(target string) ([]byte, int, bool) {
	if res.options.CacheDir == "" {
		return nil, 0, false
	}
	path := res.cachePath(target)
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) > res.options.CacheTTL {
		return nil, 0, false
	}
	data, err := readBounded(path)
	if err != nil {
		return nil, 0, false
	}
	var record cacheRecord
	if json.Unmarshal(data, &record) != nil || (record.Status != http.StatusOK && record.Status != http.StatusNotFound) {
		return nil, 0, false
	}
	return record.Body, record.Status, true
}

// cacheWrite is best effort: a cache that cannot be written only costs a later request.
func (res *resolver) cacheWrite(target string, body []byte, status int) {
	if res.options.CacheDir == "" {
		return
	}
	data, err := json.Marshal(cacheRecord{Status: status, Body: body})
	if err != nil || os.MkdirAll(res.options.CacheDir, 0o700) != nil {
		return
	}
	temporary, err := os.CreateTemp(res.options.CacheDir, "write-*.tmp")
	if err != nil {
		return
	}
	_, writeErr := temporary.Write(data)
	closeErr := temporary.Close()
	if writeErr != nil || closeErr != nil || os.Rename(temporary.Name(), res.cachePath(target)) != nil {
		_ = os.Remove(temporary.Name())
	}
}

func (res *resolver) pypiProjectURL(name string) string {
	return res.options.PyPIURL + "/pypi/" + url.PathEscape(name) + "/json"
}

func (res *resolver) pypiVersionURL(name, version string) string {
	return res.options.PyPIURL + "/pypi/" + url.PathEscape(name) + "/" + url.PathEscape(version) + "/json"
}

func (res *resolver) depsDevPackageURL(name string) string {
	return res.options.DepsDevURL + "/v3/systems/pypi/packages/" + url.PathEscape(name)
}

func (res *resolver) depsDevGraphURL(name, version string) string {
	return res.depsDevPackageURL(name) + "/versions/" + url.PathEscape(version) + ":dependencies"
}

// versions lists the releases of a package that are not yanked, from PyPI and, when PyPI does not
// know the package, from deps.dev. The list is sorted so that a choice made from it is repeatable.
func (res *resolver) versions(ctx context.Context, name string) ([]string, error) {
	var problems []string
	body, status, err := res.fetch(ctx, res.pypiProjectURL(name))
	switch {
	case err != nil:
		problems = append(problems, "PyPI: "+err.Error())
	case status == http.StatusOK:
		var project struct {
			Releases map[string][]struct {
				Yanked bool `json:"yanked"`
			} `json:"releases"`
		}
		if err := json.Unmarshal(body, &project); err != nil {
			problems = append(problems, "PyPI: unreadable release list")
			break
		}
		var found []string
		for version, files := range project.Releases {
			for _, file := range files {
				if !file.Yanked {
					found = append(found, version)
					break
				}
			}
		}
		if len(found) > 0 {
			slices.Sort(found)
			return found, nil
		}
		problems = append(problems, "PyPI: no release is available")
	default:
		problems = append(problems, "PyPI: package not found")
	}
	body, status, err = res.fetch(ctx, res.depsDevPackageURL(name))
	switch {
	case err != nil:
		problems = append(problems, "deps.dev: "+err.Error())
	case status == http.StatusOK:
		var listing struct {
			Versions []struct {
				VersionKey struct {
					Version string `json:"version"`
				} `json:"versionKey"`
				IsDeprecated bool `json:"isDeprecated"`
			} `json:"versions"`
		}
		if err := json.Unmarshal(body, &listing); err != nil {
			problems = append(problems, "deps.dev: unreadable release list")
			break
		}
		var found []string
		for _, version := range listing.Versions {
			if !version.IsDeprecated && version.VersionKey.Version != "" {
				found = append(found, version.VersionKey.Version)
			}
		}
		if len(found) > 0 {
			slices.Sort(found)
			return found, nil
		}
		problems = append(problems, "deps.dev: no release is available")
	default:
		problems = append(problems, "deps.dev: package not found")
	}
	return nil, errors.New(strings.Join(problems, "; "))
}

// pick chooses the release a requirement means: the version of an exact pin, else the newest release
// that satisfies the specifier.
func (res *resolver) pick(ctx context.Context, name, spec string) (string, error) {
	specifier, err := parsePySpecifier(spec)
	if err != nil {
		return "", err
	}
	if pin := exactPin(spec); pin != "" {
		return pin, nil
	}
	candidates, err := res.versions(ctx, name)
	if err != nil {
		return "", err
	}
	version, ok := newestMatching(specifier, candidates)
	if !ok {
		return "", fmt.Errorf("no release of %s satisfies %q", name, spec)
	}
	return version, nil
}

type graphEdge struct {
	to          int
	requirement string
	// condition is the environment marker of the requirement, when the source reports one.
	condition string
}

type graphNode struct {
	name, version string
	edges         []graphEdge
}

// resolvedGraph is the dependency graph of one release. Node 0 is that release.
type resolvedGraph struct {
	maven    bool
	nodes    []graphNode
	source   string
	warnings []string
}

func (graph *resolvedGraph) sortEdges() {
	for index := range graph.nodes {
		edges := graph.nodes[index].edges
		slices.SortFunc(edges, func(left, right graphEdge) int {
			a, b := graph.nodes[left.to], graph.nodes[right.to]
			if order := strings.Compare(a.name, b.name); order != 0 {
				return order
			}
			return strings.Compare(a.version, b.version)
		})
	}
}

// entries lists everything below node 0 as transitive dependencies, each with the path of packages that
// lead to it from the direct dependency.
func (graph *resolvedGraph) entries(scope, source string) []Entry {
	type step struct {
		index int
		path  []string
	}
	reached := map[int]bool{0: true}
	queue := []step{{index: 0}}
	var entries []Entry
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		parents := append(slices.Clone(current.path), graph.nodes[current.index].name)
		for _, edge := range graph.nodes[current.index].edges {
			if reached[edge.to] {
				continue
			}
			reached[edge.to] = true
			child := graph.nodes[edge.to]
			reason := "inferred from " + graph.source + " metadata, not from a lock file"
			if edge.condition != "" {
				reason += "; only when " + edge.condition
			}
			var entry Entry
			if graph.maven {
				entry = mavenEntry(child.name, edge.requirement, child.version, scope, slices.Clone(parents), reason)
			} else {
				entry = pythonEntry(child.name, edge.requirement, child.version, scope, Transitive, Inferred, slices.Clone(parents), reason)
			}
			entry.Source = source
			entries = append(entries, entry)
			queue = append(queue, step{index: edge.to, path: parents})
		}
	}
	return entries
}

// depsDevGraph asks deps.dev for the resolved graph of one release. ok is false when deps.dev has no
// usable answer, which sends the caller to the PyPI fallback.
func (res *resolver) depsDevGraph(ctx context.Context, name, version string) (*resolvedGraph, error) {
	return res.depsDevGraphAt(ctx, res.depsDevGraphURL(name, version), normalizePython, false)
}

// depsDevGraphAt reads the graph document at the URL, naming the packages with the given function.
func (res *resolver) depsDevGraphAt(ctx context.Context, target string, normalize func(string) string, maven bool) (*resolvedGraph, error) {
	body, status, err := res.fetch(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("deps.dev: %w", err)
	}
	if status != http.StatusOK {
		return nil, errors.New("deps.dev: release not found")
	}
	var document struct {
		Nodes []struct {
			VersionKey struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"versionKey"`
			Relation string `json:"relation"`
		} `json:"nodes"`
		Edges []struct {
			FromNode    int    `json:"fromNode"`
			ToNode      int    `json:"toNode"`
			Requirement string `json:"requirement"`
		} `json:"edges"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		return nil, errors.New("deps.dev: unreadable graph")
	}
	if document.Error != "" {
		return nil, fmt.Errorf("deps.dev: %s", document.Error)
	}
	self := -1
	for index, node := range document.Nodes {
		if node.Relation == "SELF" {
			self = index
			break
		}
	}
	if self < 0 {
		return nil, errors.New("deps.dev: graph has no root")
	}
	// Renumber so that the release itself is node 0.
	order := make([]int, 0, len(document.Nodes))
	order = append(order, self)
	for index := range document.Nodes {
		if index != self {
			order = append(order, index)
		}
	}
	position := map[int]int{}
	graph := &resolvedGraph{source: "deps.dev", maven: maven, nodes: make([]graphNode, len(order))}
	for newIndex, oldIndex := range order {
		position[oldIndex] = newIndex
		key := document.Nodes[oldIndex].VersionKey
		graph.nodes[newIndex] = graphNode{name: normalize(key.Name), version: key.Version}
	}
	for _, edge := range document.Edges {
		from, fromOK := position[edge.FromNode]
		to, toOK := position[edge.ToNode]
		if !fromOK || !toOK {
			continue
		}
		graph.nodes[from].edges = append(graph.nodes[from].edges, graphEdge{to: to, requirement: edge.Requirement})
	}
	graph.sortEdges()
	return graph, nil
}

var (
	markerExtra = regexp.MustCompile(`extra\s*==\s*["']([^"']+)["']`)
)

// distRequirement is one Requires-Dist line of a release.
type distRequirement struct {
	name, spec, marker string
	extras             []string
}

// parseDistRequirement reads a PEP 508 requirement. A direct reference (name @ url) has no version
// to look up and is dropped.
func parseDistRequirement(text string) (distRequirement, bool) {
	head, marker, _ := strings.Cut(text, ";")
	match := requirementHead.FindStringSubmatch(head)
	if match == nil {
		return distRequirement{}, false
	}
	rest := strings.TrimSpace(match[3])
	if strings.HasPrefix(rest, "@") {
		return distRequirement{}, false
	}
	rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(rest, "("), ")"))
	if rest != "" && !strings.ContainsAny(rest[:1], "<>=!~") {
		return distRequirement{}, false
	}
	requirement := distRequirement{name: normalizePython(match[1]), spec: strings.Join(strings.Fields(rest), ""), marker: strings.TrimSpace(marker)}
	for _, extra := range strings.Split(strings.Trim(match[2], "[]"), ",") {
		if extra = normalizePython(extra); extra != "" {
			requirement.extras = append(requirement.extras, extra)
		}
	}
	return requirement, true
}

// appliesTo reports whether the requirement is active when the parent was installed with the given
// extras. Other environment markers cannot be judged without a target environment, so the requirement
// is kept and the marker is reported instead, as a universal lock file does.
func (requirement distRequirement) appliesTo(extras []string) bool {
	found := markerExtra.FindAllStringSubmatch(requirement.marker, -1)
	if len(found) == 0 {
		return true
	}
	for _, match := range found {
		if slices.Contains(extras, normalizePython(match[1])) {
			return true
		}
	}
	return false
}

// condition is the marker text worth showing: the part of the marker that is not about extras.
func (requirement distRequirement) condition() string {
	if requirement.marker == "" || markerExtra.MatchString(requirement.marker) {
		return ""
	}
	return requirement.marker
}

// pypiGraph walks Requires-Dist metadata from PyPI, choosing the newest release that satisfies each
// requirement. It is the fallback for releases deps.dev cannot resolve. Each package appears once, at the
// first version chosen for it, and conflicts between requirements are not resolved.
func (res *resolver) pypiGraph(ctx context.Context, name, version string) (*resolvedGraph, error) {
	graph := &resolvedGraph{source: "PyPI", nodes: []graphNode{{name: name, version: version}}}
	type pending struct {
		index  int
		extras []string
	}
	index := map[string]int{name: 0}
	queue := []pending{{index: 0}}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		node := graph.nodes[current.index]
		body, status, err := res.fetch(ctx, res.pypiVersionURL(node.name, node.version))
		if err != nil {
			return nil, fmt.Errorf("PyPI: %w", err)
		}
		if status != http.StatusOK {
			if current.index == 0 {
				return nil, fmt.Errorf("PyPI: release %s %s not found", node.name, node.version)
			}
			graph.warnings = append(graph.warnings, fmt.Sprintf("%s %s has no PyPI metadata; its dependencies are not listed", node.name, node.version))
			continue
		}
		var document struct {
			Info struct {
				RequiresDist []string `json:"requires_dist"`
			} `json:"info"`
		}
		if err := json.Unmarshal(body, &document); err != nil {
			return nil, errors.New("PyPI: unreadable release metadata")
		}
		for _, line := range document.Info.RequiresDist {
			requirement, ok := parseDistRequirement(line)
			if !ok || !requirement.appliesTo(current.extras) {
				continue
			}
			child, known := index[requirement.name]
			if !known {
				if len(graph.nodes) >= res.options.MaxPackages {
					graph.warnings = append(graph.warnings, fmt.Sprintf("stopped after %d packages for %s; the rest were not listed", res.options.MaxPackages, name))
					queue = nil
					break
				}
				chosen, err := res.pick(ctx, requirement.name, requirement.spec)
				if err != nil {
					graph.warnings = append(graph.warnings, fmt.Sprintf("%s (required by %s): %v", requirement.name, node.name, err))
					continue
				}
				child = len(graph.nodes)
				index[requirement.name] = child
				graph.nodes = append(graph.nodes, graphNode{name: requirement.name, version: chosen})
				queue = append(queue, pending{index: child, extras: requirement.extras})
			}
			graph.nodes[current.index].edges = append(graph.nodes[current.index].edges,
				graphEdge{to: child, requirement: requirement.spec, condition: requirement.condition()})
		}
	}
	graph.sortEdges()
	return graph, nil
}

// graph resolves one direct requirement: deps.dev first, then PyPI metadata.
func (res *resolver) graph(ctx context.Context, name, version string) (*resolvedGraph, error) {
	graph, depsDevErr := res.depsDevGraph(ctx, name, version)
	if depsDevErr == nil {
		return graph, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	graph, pypiErr := res.pypiGraph(ctx, name, version)
	if pypiErr == nil {
		graph.warnings = append(graph.warnings, fmt.Sprintf("%s %s: %v; used PyPI metadata instead", name, version, depsDevErr))
		return graph, nil
	}
	return nil, fmt.Errorf("%v; %v", depsDevErr, pypiErr)
}

type resolveTask struct {
	entry Entry
	// boms are the BOMs consulted for a Maven or Gradle entry; maven selects that kind of task.
	boms  []Bom
	maven bool
}

type resolveOutcome struct {
	entries  []Entry
	warnings []string
	err      error
}

func (res *resolver) resolveOne(ctx context.Context, task resolveTask) resolveOutcome {
	if task.maven {
		return res.resolveMaven(ctx, task)
	}
	declared := task.entry
	version, err := res.pick(ctx, declared.Artifact, declared.Requested)
	if err != nil {
		return resolveOutcome{err: err}
	}
	graph, err := res.graph(ctx, declared.Artifact, version)
	if err != nil {
		return resolveOutcome{err: err}
	}
	reason := "newest release satisfying " + declared.Requested
	if declared.Requested == "" {
		reason = "newest release"
	}
	if exactPin(declared.Requested) != "" {
		reason = "pinned release"
	}
	direct := pythonEntry(declared.Artifact, declared.Requested, version, declared.Scope, Direct, Inferred, nil,
		reason+"; dependencies from "+graph.source)
	direct.Source = declared.Source
	entries := append([]Entry{direct}, graph.entries(declared.Scope, declared.Source)...)
	return resolveOutcome{entries: entries, warnings: graph.warnings}
}

// Resolve adds the transitive dependencies of the Python, Maven and Gradle dependencies that the inventory
// only declares. Each declared direct dependency is replaced by an entry with the version it resolves to
// and is followed by its dependencies, all with the evidence Inferred. A Maven or Gradle dependency
// without a version takes the one a bill of materials manages. Dependencies that cannot be resolved stay
// declared and produce a warning. Lock-file and resolved-tree entries are never touched, so they always win.
func Resolve(ctx context.Context, inventory Inventory, options ResolveOptions) Inventory {
	res := newResolver(options)
	excluded := map[string]bool{}
	for _, name := range options.Exclude {
		excluded[normalizePython(name)] = true
	}
	var tasks []resolveTask
	var warnings []string
	var kept []Entry
	failedSources := map[string]bool{}
	skip := func(entry Entry, warning string) {
		warnings = append(warnings, warning)
		kept = append(kept, entry)
		for _, source := range strings.Split(entry.Source, ",") {
			failedSources[source] = true
		}
	}
	for _, entry := range inventory.Entries {
		if entry.Evidence != Declared || entry.Relationship != Direct || (entry.Ecosystem != pypi && entry.Ecosystem != "") {
			kept = append(kept, entry)
			continue
		}
		if entry.Ecosystem == "" {
			label := entry.Group + ":" + entry.Artifact
			switch {
			case isBomEntry(entry, inventory.Boms) || isBomEntry(entry, options.Boms):
				entry.Reason = "BOM: it manages versions and is not a library"
				kept = append(kept, entry)
			case excludedMaven(options.Exclude, entry.Group, entry.Artifact):
				skip(entry, fmt.Sprintf("%s: not looked up: excluded", label))
			default:
				tasks = append(tasks, resolveTask{entry: entry, maven: true, boms: applicableBoms(options.Boms, inventory.Boms, entry.Source)})
			}
			continue
		}
		switch {
		case strings.HasPrefix(entry.Requested, "@ "):
			skip(entry, fmt.Sprintf("%s: not looked up: it comes from a direct reference (%s)", entry.Artifact, entry.Requested))
		case excluded[entry.Artifact]:
			skip(entry, fmt.Sprintf("%s: not looked up: excluded", entry.Artifact))
		default:
			tasks = append(tasks, resolveTask{entry: entry})
		}
	}
	if len(tasks) == 0 {
		return inventory
	}

	outcomes := make([]resolveOutcome, len(tasks))
	slots := make(chan struct{}, res.options.Concurrency)
	var group sync.WaitGroup
	for index := range tasks {
		group.Add(1)
		slots <- struct{}{}
		go func() {
			defer group.Done()
			defer func() { <-slots }()
			outcomes[index] = res.resolveOne(ctx, tasks[index])
		}()
	}
	group.Wait()

	resolvedSources := map[string]bool{}
	resolvedPython, resolvedMaven := 0, 0
	var unmanaged []string
	for index, task := range tasks {
		outcome := outcomes[index]
		sources := strings.Split(task.entry.Source, ",")
		label := task.entry.Artifact
		if task.maven {
			label = task.entry.Group + ":" + task.entry.Artifact
		}
		warnings = append(warnings, outcome.warnings...)
		if outcome.err != nil {
			if errors.Is(outcome.err, errNoVersion) {
				unmanaged = append(unmanaged, label)
			} else {
				warnings = append(warnings, fmt.Sprintf("%s: not resolved: %v", label, outcome.err))
			}
			kept = append(kept, task.entry)
			for _, source := range sources {
				failedSources[source] = true
			}
			continue
		}
		if task.maven {
			resolvedMaven++
		} else {
			resolvedPython++
		}
		kept = append(kept, outcome.entries...)
		for _, source := range sources {
			resolvedSources[source] = true
		}
	}
	if len(unmanaged) > 0 {
		unmanaged = slices.Compact(slices.Sorted(slices.Values(unmanaged)))
		warnings = append(warnings, fmt.Sprintf("%d dependencies declare no version and no known BOM manages them, so they stay declared: %s "+
			"(a build plugin may set their versions; pass --resolve-bom group:artifact:version)", len(unmanaged), summarizeNames(unmanaged)))
	}
	if resolvedPython > 0 {
		warnings = append(warnings, fmt.Sprintf("transitive dependencies of %d declared package(s) are inferred from PyPI and deps.dev metadata, "+
			"not read from a lock file; versions can differ from what the project installs (generate a lock file for exact versions)", resolvedPython))
	}
	if resolvedMaven > 0 {
		warnings = append(warnings, fmt.Sprintf("transitive dependencies of %d declared Maven/Gradle dependencies are inferred from deps.dev metadata, "+
			"not from a resolved build; Gradle conflict resolution, resolutionStrategy, constraints and the project's own BOM overrides are not applied, "+
			"so versions can differ (supply 'gradle dependencies' output or a gradle.lockfile for exact versions)", resolvedMaven))
	}
	for _, warning := range inventory.Warnings {
		if source, _, found := strings.Cut(warning, ": no lock file for "); found && resolvedSources[source] && !failedSources[source] {
			continue
		}
		warnings = append(warnings, warning)
	}
	merged := Merge(Inventory{Entries: kept, Warnings: warnings, Boms: inventory.Boms})
	merged.Complete = inventory.Complete
	return merged
}
