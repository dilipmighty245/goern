// Package scan runs a deliberately small Python source/sink catalog. Findings
// are static value-flow candidates requiring review, not confirmed exploits or
// evidence that a repository is safe when no paths are found.
package scan

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/passes"
	"goern/query/taint"
)

type Rule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	CWE         string `json:"cwe"`
	Language    string `json:"language"`
	// Tags select rules: a rule with the tag "default" runs unless Options.Tags
	// names others. A rule with no tags is a default rule.
	Tags []string `json:"tags,omitempty"`
}

// HasTag reports whether the rule carries the tag; a rule without tags is "default".
func (r Rule) HasTag(tag string) bool {
	if len(r.Tags) == 0 {
		return tag == "default"
	}
	for _, t := range r.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

var catalog = []Rule{
	{ID: "python.sql-input", Name: "SQL statement input", Description: "User input reaches SQL statement text; review SQL construction and database semantics.", CWE: "CWE-89", Language: "python"},
	{ID: "python.shell-input", Name: "Shell command input", Description: "User input reaches a subprocess command with shell=True or an os.system command.", CWE: "CWE-78", Language: "python"},
	{ID: "python.eval-input", Name: "Dynamic expression input", Description: "User input reaches code evaluation; review the specific evaluator and dependency version.", CWE: "CWE-95", Language: "python"},
	{ID: "python.pickle-input", Name: "Pickle input", Description: "User input reaches pickle.loads; review trust and deserialization behavior.", CWE: "CWE-502", Language: "python"},
	{ID: "python.yaml-input", Name: "YAML loader input", Description: "User input reaches yaml.load without an explicitly recognized safe loader.", CWE: "CWE-502", Language: "python"},
	{ID: "python.http-url-input", Name: "HTTP URL input", Description: "User input reaches an outgoing HTTP URL; review validation, redirects and destination restrictions.", CWE: "CWE-918", Language: "python"},
	{ID: "python.file-path-input", Name: "File path input", Description: "User input reaches an open() path; review containment and intended access.", CWE: "CWE-22", Language: "python"},
}

func init() {
	catalog = append(catalog, taggedCatalog()...)
	catalog = append(catalog, cQueryCatalog...)
}

func Rules() []Rule { return append([]Rule(nil), catalog...) }

type Finding struct {
	RuleID string `json:"rule_id"`
	// Kind is "flow" for a value-flow candidate and "call" for a call of a function
	// that a rule flags by name (no path).
	Kind     string        `json:"kind"`
	Source   schema.NodeID `json:"source"`
	Sink     schema.NodeID `json:"sink"`
	Elements []Location    `json:"elements"`
	Path     taint.Path    `json:"path"`
}
type Location struct {
	Node          schema.NodeID `json:"id"`
	Kind          string        `json:"kind"`
	File          string        `json:"file"`
	Line          uint32        `json:"line"`
	Column        uint32        `json:"column"`
	Code          string        `json:"code"`
	CodeTruncated bool          `json:"code_truncated,omitempty"`
}
type Report struct {
	Status      string            `json:"status"`
	Language    string            `json:"language"`
	Coverage    string            `json:"coverage"`
	Findings    []Finding         `json:"candidates"`
	SourceCount int               `json:"source_count"`
	SinkCount   int               `json:"sink_argument_count"`
	Truncated   bool              `json:"truncated"`
	Reasons     []string          `json:"truncation_reasons,omitempty"`
	Overlay     passes.Provenance `json:"overlay"`
}
type Options struct {
	Taint       taint.Options
	MaxFindings int
	// Tags select the C rules to run, as Joern's query tags do: empty runs the
	// "default" rules; "all" runs every rule; otherwise rules with any listed tag.
	Tags []string
}

// selected reports whether the options choose a rule.
func (o Options) selected(rule Rule) bool {
	if len(o.Tags) == 0 {
		return rule.HasTag("default")
	}
	for _, tag := range o.Tags {
		if tag == "all" || rule.HasTag(tag) {
			return true
		}
	}
	return false
}

var sourcePattern = regexp.MustCompile(`^(?:(?:self\.)?request\.(?:(?:form|args|values|cookies|headers|files|GET|POST|FILES)(?:\.get\(|\[)|get_json\(|(?:data|body)$)|input\()`)

func Run(ctx context.Context, store *graph.Graph, options Options) (Report, error) {
	report := Report{Status: "analyzed", Language: "python", Coverage: "partial Python catalog; candidates require review; no-path results are not a safety verdict", Findings: make([]Finding, 0)}
	var err error
	if err := taint.ValidateOptions(options.Taint); err != nil {
		return report, err
	}
	report.Overlay, err = passes.ReadProvenance(store)
	if err != nil {
		return report, err
	}
	if options.MaxFindings == 0 {
		options.MaxFindings = 200
	}
	if options.MaxFindings < 1 || options.MaxFindings > 10000 {
		return report, fmt.Errorf("scan: max findings must be 1..10000")
	}
	if report.Overlay.Report.Language == "NEWC" {
		return runC(ctx, store, options, report)
	}
	if report.Overlay.Report.Language == "JAVASRC" {
		return runJava(ctx, store, options, report)
	}
	var sources []schema.NodeID
	var sinks []sink
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if uint32(call)&255 == 0 {
			if err := ctx.Err(); err != nil {
				return report, err
			}
		}
		name, code := store.String(call, schema.Name), store.String(call, schema.Code)
		if sourcePattern.MatchString(code) {
			sources = append(sources, call)
		}
		rule, argument := -1, int32(1)
		switch name {
		case "execute", "executemany", "raw":
			rule = 0
		case "Popen", "run", "call", "check_call", "check_output":
			cursor := store.Out(call, schema.Argument)
			for cursor.Next() {
				if store.String(cursor.Node(), schema.ArgumentName) == "shell" && store.String(cursor.Node(), schema.Code) == "True" {
					rule = 1
				}
			}
		case "system", "popen":
			if strings.HasPrefix(code, "os.") {
				rule = 1
			}
		case "eval", "exec", "compile":
			rule = 2
		case "loads":
			if strings.HasPrefix(code, "pickle.") {
				rule = 3
			}
		case "load":
			if strings.HasPrefix(code, "yaml.") {
				safe := false
				cursor := store.Out(call, schema.Argument)
				for cursor.Next() {
					if store.String(cursor.Node(), schema.ArgumentName) == "Loader" {
						value := store.String(cursor.Node(), schema.Code)
						safe = value == "yaml.SafeLoader" || value == "yaml.CSafeLoader"
					}
				}
				if !safe {
					rule = 4
				}
			}
		case "get", "post", "put", "delete", "patch", "head", "request":
			if strings.HasPrefix(code, "requests.") || strings.HasPrefix(code, "httpx.") {
				rule = 5
				if name == "request" {
					argument = 2
				}
			}
		case "open":
			rule = 6
		}
		if rule >= 0 {
			cursor := store.Out(call, schema.Argument)
			for cursor.Next() {
				node := cursor.Node()
				key := store.String(node, schema.ArgumentName)
				if store.Int(node, schema.ArgumentIndex) == argument || (rule == 5 && key == "url") {
					sinks = append(sinks, sink{node, rule})
				}
			}
		}
	}
	err = search(ctx, store, options, &report, len(sources), func(int) []schema.NodeID { return sources }, sinks)
	return report, err
}

// sink is an argument node that a rule of the catalog wants to see no input in.
type sink struct {
	node schema.NodeID
	rule int
}

// search runs the backward query from every sink and appends the candidates.
func search(ctx context.Context, store *graph.Graph, options Options, report *Report, sourceCount int, sourcesFor func(rule int) []schema.NodeID, sinks []sink) error {
	report.SourceCount, report.SinkCount = sourceCount, len(sinks)
	for _, sink := range sinks {
		if err := ctx.Err(); err != nil {
			return err
		}
		remaining := options.MaxFindings - len(report.Findings)
		if remaining <= 0 {
			report.Truncated = true
			report.Reasons = append(report.Reasons, "findings")
			break
		}
		limits := options.Taint
		if limits.MaxPaths == 0 || limits.MaxPaths > remaining {
			limits.MaxPaths = remaining
		}
		result, err := taint.ReachableByFlows(ctx, store, []schema.NodeID{sink.node}, sourcesFor(sink.rule), limits)
		if err != nil {
			return err
		}
		if result.Truncated {
			report.Truncated = true
			for _, reason := range result.Reasons {
				found := false
				for _, previous := range report.Reasons {
					if previous == reason {
						found = true
						break
					}
				}
				if !found {
					report.Reasons = append(report.Reasons, reason)
				}
			}
		}
		for _, path := range result.Paths {
			finding := Finding{RuleID: catalog[sink.rule].ID, Kind: "flow", Source: path.Nodes[0], Sink: sink.node, Path: path}
			for _, node := range path.Nodes {
				code := store.String(node, schema.Code)
				truncated := len(code) > 512
				if truncated {
					code = code[:512]
					for len(code) > 0 && !utf8.ValidString(code) {
						code = code[:len(code)-1]
					}
				}
				finding.Elements = append(finding.Elements, Location{Node: node, Kind: store.NodeKind(node).String(), File: strings.Clone(store.String(node, schema.Filename)), Line: store.Uint(node, schema.LineNumber), Column: store.Uint(node, schema.ColumnNumber), Code: strings.Clone(code), CodeTruncated: truncated})
			}
			report.Findings = append(report.Findings, finding)
		}
	}
	return ctx.Err()
}
