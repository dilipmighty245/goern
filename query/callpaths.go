package query

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// CallPathOptions bounds representative call paths, independently of value flow.
// Empty EntryFullNameRegex selects the built-in Java HTTP/GraphQL annotations.
type CallPathOptions struct {
	EntryFullNameRegex, SinkFullNameRegex   string
	MaxDepth, MaxEdges, MaxStates, MaxPaths int
}

// EntryPoint states how a method was selected, without claiming runtime exposure.
type EntryPoint struct {
	Method     schema.NodeID `json:"method"`
	FullName   string        `json:"full_name"`
	Kind       string        `json:"kind"`
	Evidence   string        `json:"evidence"`
	Annotation string        `json:"annotation,omitempty"`
	File       string        `json:"file,omitempty"`
	Line       uint32        `json:"line,omitempty"`
}

// CallPathStep records graph evidence, not a guarantee of runtime dispatch.
type CallPathStep struct {
	Caller   string        `json:"caller"`
	Callee   string        `json:"callee"`
	Call     schema.NodeID `json:"call"`
	Resolved bool          `json:"resolved"`
	Evidence string        `json:"evidence"`
	File     string        `json:"file,omitempty"`
	Line     uint32        `json:"line,omitempty"`
	Code     string        `json:"code,omitempty"`
}

type CallPath struct {
	Status     string         `json:"status"`
	EntryPoint EntryPoint     `json:"entry_point"`
	Steps      []CallPathStep `json:"steps"`
	Flow       *CallPathFlow  `json:"flow,omitempty"`
}

type CallPathResult struct {
	Paths       []CallPath
	EntryPoints int
	SinkSites   int
	Edges       int
	States      int
	Truncated   bool
	Reasons     []string
	Flow        *CallPathFlowSummary
}

// ValidateCallPathOptions rejects invalid selectors and budgets before graph IO.
func ValidateCallPathOptions(options CallPathOptions) error {
	if options.SinkFullNameRegex == "" {
		return fmt.Errorf("query: --sink-full-name-regex is required")
	}
	if options.MaxDepth < 1 || options.MaxDepth > MaxCallGraphDepth ||
		options.MaxEdges < 1 || options.MaxEdges > MaxCallGraphEdges ||
		options.MaxStates < 1 || options.MaxStates > 5_000_000 || options.MaxPaths < 1 || options.MaxPaths > 10000 {
		return fmt.Errorf("query: call path budgets require depth 1..256, edges 1..1000000, states 1..5000000, paths 1..10000")
	}
	for _, pattern := range []string{options.EntryFullNameRegex, options.SinkFullNameRegex} {
		if _, err := regexp.Compile(`^(?:` + pattern + `)$`); err != nil {
			return fmt.Errorf("query: invalid call path selector: %w", err)
		}
	}
	return nil
}

// BuildCallPaths finds a shortest representative per entry method, sink call site
// and target. Paths follow existing CALL edges and inferred terminal sink names;
// function references and matching bare method names never create new links.
// Strings borrow graph storage, which must remain open while consuming the result.
func BuildCallPaths(ctx context.Context, store *graph.Graph, options CallPathOptions) (CallPathResult, error) {
	result := CallPathResult{Paths: make([]CallPath, 0)}
	if err := ValidateCallPathOptions(options); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	entries, err := callPathEntries(ctx, store, options.EntryFullNameRegex)
	if err != nil {
		return result, err
	}
	result.EntryPoints = len(entries)
	callgraph, err := BuildCallGraph(ctx, store, CallGraphOptions{
		Roots: options.SinkFullNameRegex, Direction: Callers, MaxDepth: options.MaxDepth, MaxEdges: options.MaxEdges,
	})
	if err != nil {
		return result, err
	}
	result.Edges = len(callgraph.Edges)
	result.Truncated, result.Reasons = callgraph.Truncated, slices.Clone(callgraph.Reasons)
	sinkPattern := regexp.MustCompile(`^(?:` + options.SinkFullNameRegex + `)$`)
	callers := make(map[string][]CallSite)
	var sinks []CallSite
	for _, edge := range callgraph.Edges {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if edge.Resolved {
			callers[edge.Callee] = append(callers[edge.Callee], edge)
		}
		if sinkPattern.MatchString(edge.Callee) {
			sinks = append(sinks, edge)
		}
	}
	result.SinkSites = len(sinks)
	for _, sink := range sinks {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if result.States == options.MaxStates {
			result.truncate("states")
			break
		}
		queue := []callPathState{{edge: sink, parent: -1, depth: 1}}
		seen := map[string]bool{sink.Caller: true}
		result.States++
		for position := 0; position < len(queue); position++ {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			state := queue[position]
			if entry, ok := entries[state.edge.Caller]; ok {
				if len(result.Paths) == options.MaxPaths {
					result.truncate("paths")
					return result, nil
				}
				path := CallPath{Status: "CANDIDATE", EntryPoint: entry}
				for index := position; index >= 0; index = queue[index].parent {
					path.Steps = append(path.Steps, describeCallPathStep(store, queue[index].edge))
				}
				result.Paths = append(result.Paths, path)
			}
			for _, edge := range callers[state.edge.Caller] {
				if seen[edge.Caller] {
					continue
				}
				if state.depth == options.MaxDepth {
					result.truncate("depth")
					continue
				}
				if result.States == options.MaxStates {
					result.truncate("states")
					return result, nil
				}
				seen[edge.Caller] = true
				queue = append(queue, callPathState{edge: edge, parent: position, depth: state.depth + 1})
				result.States++
			}
		}
	}
	return result, ctx.Err()
}

type callPathState struct {
	edge          CallSite
	parent, depth int
}

func (result *CallPathResult) truncate(reason string) {
	result.Truncated = true
	if !slices.Contains(result.Reasons, reason) {
		result.Reasons = append(result.Reasons, reason)
	}
}

func describeCallPathStep(store *graph.Graph, edge CallSite) CallPathStep {
	evidence := "inferred-target"
	if edge.Resolved {
		evidence = "call-edge"
	}
	code := store.String(edge.Call, schema.Code)
	if len(code) > 240 {
		end := 240
		for end > 0 && !utf8.RuneStart(code[end]) {
			end--
		}
		code = code[:end]
	}
	return CallPathStep{
		Caller: edge.Caller, Callee: edge.Callee, Call: edge.Call, Resolved: edge.Resolved, Evidence: evidence,
		File: store.String(edge.Call, schema.Filename), Line: store.Uint(edge.Call, schema.LineNumber), Code: code,
	}
}

func callPathEntries(ctx context.Context, store *graph.Graph, pattern string) (map[string]EntryPoint, error) {
	entries := make(map[string]EntryPoint)
	var selector *regexp.Regexp
	if pattern != "" {
		selector = regexp.MustCompile(`^(?:` + pattern + `)$`)
	}
	first, end := store.NodeRange(schema.Method)
	for method := first; method < end; method++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := store.String(method, schema.FullName)
		if name == "" || store.Byte(method, schema.IsExternal) != 0 {
			continue
		}
		entry := EntryPoint{Method: method, FullName: name, File: store.String(method, schema.Filename), Line: store.Uint(method, schema.LineNumber)}
		if selector != nil {
			if selector.MatchString(name) {
				entry.Kind, entry.Evidence = "selected-method", "selector"
				entries[name] = entry
			}
			continue
		}
		children := store.Out(method, schema.AST)
		for children.Next() {
			annotation := children.Node()
			if store.NodeKind(annotation) != schema.Annotation {
				continue
			}
			full := store.String(annotation, schema.FullName)
			kind := callPathAnnotation(full)
			if kind != "" {
				entry.Kind, entry.Annotation, entry.Evidence = kind, full, "framework-annotation"
				entries[name] = entry
				break
			}
			if !strings.Contains(full, ".") {
				if kind = callPathAnnotation("org.springframework.web.bind.annotation." + full); kind == "" {
					kind = callPathAnnotation("com.netflix.graphql.dgs." + full)
				}
				if kind != "" {
					entry.Kind, entry.Annotation, entry.Evidence = kind, full, "annotation-name-only"
					entries[name] = entry
				}
			}
		}
	}
	return entries, nil
}

func callPathAnnotation(name string) string {
	switch name {
	case "org.springframework.web.bind.annotation.RequestMapping", "org.springframework.web.bind.annotation.GetMapping",
		"org.springframework.web.bind.annotation.PostMapping", "org.springframework.web.bind.annotation.PutMapping",
		"org.springframework.web.bind.annotation.PatchMapping", "org.springframework.web.bind.annotation.DeleteMapping":
		return "http-handler"
	case "com.netflix.graphql.dgs.DgsQuery", "com.netflix.graphql.dgs.DgsMutation", "com.netflix.graphql.dgs.DgsData":
		return "graphql-handler"
	default:
		return ""
	}
}
