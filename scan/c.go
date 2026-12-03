package scan

import (
	"context"
	"regexp"
	"strings"
	"unicode/utf8"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// cCatalog follows Joern's C queries (querydb scanners.c.DangerousFunctions and
// scanners.ghidra.UserInputIntoDangerousFunctions): functions flagged by name,
// and getenv reaching the source buffer of strcpy. The two input-to-sink rules
// marked "Goern addition" are not in Joern's catalog.
var cCatalog = []Rule{
	{ID: "c.call-to-gets", Name: "Insecure function gets() used", Description: "Avoid the gets function: it can lead to reads beyond buffer boundaries and cause buffer overflows. Some secure alternatives are fgets and gets_s.", CWE: "CWE-242", Language: "c"},
	{ID: "c.format-controlled-printf", Name: "Non-constant format string passed to printf/sprintf/vsprintf", Description: "Avoid user controlled format strings in printf, sprintf and vsprintf: they can cause memory corruption. Some secure alternatives are snprintf and vsnprintf.", CWE: "CWE-134", Language: "c"},
	{ID: "c.call-to-scanf", Name: "Insecure function scanf() used", Description: "Avoid the scanf function: it can lead to reads beyond buffer boundaries and cause buffer overflows. A secure alternative is fgets.", CWE: "CWE-120", Language: "c"},
	{ID: "c.call-to-strcat", Name: "Insecure function strcat() or strncat() used", Description: "Avoid strcat and strncat: they can write beyond the destination buffer. Secure alternatives are strlcat and strcat_s.", CWE: "CWE-120", Language: "c"},
	{ID: "c.call-to-strcpy", Name: "Insecure function strcpy() or strncpy() used", Description: "Avoid strcpy and strncpy: they can write beyond the destination buffer. Secure alternatives are strlcpy and strcpy_s.", CWE: "CWE-120", Language: "c"},
	{ID: "c.call-to-strtok", Name: "Insecure function strtok() used", Description: "Avoid strtok: it modifies its input and keeps hidden static state, which is not thread-safe.", CWE: "CWE-676", Language: "c"},
	{ID: "c.call-to-getwd", Name: "Insecure function getwd() used", Description: "Avoid getwd: it can write beyond a PATH_MAX buffer. A secure alternative is getcwd.", CWE: "CWE-120", Language: "c"},
	{ID: "c.getenv-to-strcpy", Name: "getenv result used as the source buffer of strcpy", Description: "User input ends up in the source buffer argument of strcpy, which might overflow the destination buffer.", CWE: "CWE-120", Language: "c"},
	{ID: "c.input-to-system", Name: "Input reaches a command (Goern addition)", Description: "Input from getenv, fgets, gets, read, recv or the arguments of main reaches the command of system or popen. Not part of Joern's catalog.", CWE: "CWE-78", Language: "c"},
	{ID: "c.input-to-format", Name: "Input reaches a format string (Goern addition)", Description: "Input from getenv, fgets, gets, read, recv or the arguments of main reaches the format of printf, sprintf, snprintf or fprintf. Not part of Joern's catalog.", CWE: "CWE-134", Language: "c"},
}

// taggedCatalog is cCatalog with the tags of Joern's query bundles.
func taggedCatalog() []Rule {
	tags := map[string][]string{
		"c.call-to-gets": {"badfn", "default"}, "c.format-controlled-printf": {"badfn", "default"}, "c.call-to-scanf": {"badfn", "default"},
		"c.call-to-strcat": {"badfn", "default"}, "c.call-to-strcpy": {"badfn", "default"}, "c.call-to-strtok": {"badfn", "default"},
		"c.call-to-getwd": {"badfn", "default"}, "c.getenv-to-strcpy": {"badfn", "default"},
		"c.input-to-system": {"goern", "default"}, "c.input-to-format": {"goern", "default"},
	}
	result := make([]Rule, len(cCatalog))
	for i, rule := range cCatalog {
		rule.Tags = tags[rule.ID]
		result[i] = rule
	}
	return result
}

func cRule(id string) int {
	for i, rule := range catalog {
		if rule.ID == id {
			return i
		}
	}
	panic("scan: unknown rule " + id)
}

// flaggedByName are Joern's `cpg.method("(?i)...").callIn` rules: a regular
// expression that must match the whole callee name, ignoring case.
var flaggedByName = []struct {
	pattern *regexp.Regexp
	rule    string
	// literal is the argument that must not be a literal for the call to be flagged;
	// zero flags every call.
	literal int32
}{
	{regexp.MustCompile(`(?i)^gets$`), "c.call-to-gets", 0},
	{regexp.MustCompile(`(?i)^printf$`), "c.format-controlled-printf", 1},
	{regexp.MustCompile(`(?i)^(sprintf|vsprintf)$`), "c.format-controlled-printf", 2},
	{regexp.MustCompile(`(?i)^scanf$`), "c.call-to-scanf", 0},
	{regexp.MustCompile(`(?i)^(strcat|strncat)$`), "c.call-to-strcat", 0},
	{regexp.MustCompile(`(?i)^(strcpy|strncpy)$`), "c.call-to-strcpy", 0},
	{regexp.MustCompile(`(?i)^strtok$`), "c.call-to-strtok", 0},
	{regexp.MustCompile(`(?i)^getwd$`), "c.call-to-getwd", 0},
}

// inputArgument is the argument that a call of an input function fills (or, for
// getenv, the call itself, which is 0): the buffer is a definition of the call.
var inputArgument = map[string]int32{"getenv": 0, "fgets": 1, "gets": 1, "fread": 1, "read": 2, "recv": 2, "recvfrom": 2}

// formatArgument is the index of the format string of a printf-family call.
var formatArgument = map[string]int32{"printf": 1, "sprintf": 2, "snprintf": 3, "fprintf": 2, "vprintf": 1, "vsprintf": 2}

func argumentOf(store *graph.Graph, call schema.NodeID, index int32) schema.NodeID {
	cursor := store.Out(call, schema.Argument)
	for cursor.Next() {
		if store.Int(cursor.Node(), schema.ArgumentIndex) == index {
			return cursor.Node()
		}
	}
	return 0
}

func location(store *graph.Graph, node schema.NodeID) Location {
	code := store.String(node, schema.Code)
	truncated := len(code) > 512
	if truncated {
		code = code[:512]
		for len(code) > 0 && !utf8.ValidString(code) {
			code = code[:len(code)-1]
		}
	}
	return Location{Node: node, Kind: store.NodeKind(node).String(), File: strings.Clone(store.String(node, schema.Filename)), Line: store.Uint(node, schema.LineNumber), Column: store.Uint(node, schema.ColumnNumber), Code: strings.Clone(code), CodeTruncated: truncated}
}

func runC(ctx context.Context, store *graph.Graph, options Options, report Report) (Report, error) {
	report.Language = "c"
	report.Coverage = "partial C and C++ catalog following Joern's C queries; the preprocessor expands macros but there is no type checker or alias analysis across calls; candidates require review; no-path results are not a safety verdict"
	var sources []schema.NodeID
	var sinks []sink
	chosen := make(map[string]bool)
	for _, rule := range taggedCatalog() {
		chosen[rule.ID] = options.selected(rule)
	}
	getenvToStrcpy, toSystem, toFormat := cRule("c.getenv-to-strcpy"), cRule("c.input-to-system"), cRule("c.input-to-format")
	getenvCalls := make(map[schema.NodeID]bool)
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		if uint32(call)&255 == 0 {
			if err := ctx.Err(); err != nil {
				return report, err
			}
		}
		name := store.String(call, schema.Name)
		if strings.HasPrefix(name, "<operator>.") {
			continue
		}
		for _, flagged := range flaggedByName {
			if !chosen[flagged.rule] || !flagged.pattern.MatchString(name) {
				continue
			}
			if flagged.literal != 0 {
				argument := argumentOf(store, call, flagged.literal)
				if argument == 0 || store.NodeKind(argument) == schema.Literal {
					continue
				}
			}
			if len(report.Findings) >= options.MaxFindings {
				report.Truncated = true
				report.Reasons = appendOnce(report.Reasons, "findings")
				continue
			}
			report.Findings = append(report.Findings, Finding{RuleID: flagged.rule, Kind: "call", Source: call, Sink: call, Elements: []Location{location(store, call)}})
		}
		if position, input := inputArgument[name]; input {
			node := call
			if position != 0 {
				node = argumentOf(store, call, position)
			}
			if node != 0 {
				sources = append(sources, node)
				if name == "getenv" {
					getenvCalls[node] = true
				}
			}
		}
		switch name {
		case "strcpy":
			if argument := argumentOf(store, call, 2); argument != 0 && chosen["c.getenv-to-strcpy"] {
				sinks = append(sinks, sink{argument, getenvToStrcpy})
			}
		case "system", "popen":
			if argument := argumentOf(store, call, 1); argument != 0 && chosen["c.input-to-system"] {
				sinks = append(sinks, sink{argument, toSystem})
			}
		}
		if position, format := formatArgument[name]; format && chosen["c.input-to-format"] {
			if argument := argumentOf(store, call, position); argument != 0 && store.NodeKind(argument) != schema.Literal {
				sinks = append(sinks, sink{argument, toFormat})
			}
		}
	}
	// The arguments of main are input too.
	first, end = store.NodeRange(schema.Method)
	for method := first; method < end; method++ {
		if store.String(method, schema.Name) != "main" {
			continue
		}
		cursor := store.Out(method, schema.AST)
		for cursor.Next() {
			if node := cursor.Node(); store.NodeKind(node) == schema.MethodParameterIn && store.Int(node, schema.Index) == 2 {
				sources = append(sources, node)
			}
		}
	}
	forRule := func(rule int) []schema.NodeID {
		if rule != getenvToStrcpy {
			return sources
		}
		// Joern's query starts at the result of getenv only.
		var result []schema.NodeID
		for _, node := range sources {
			if getenvCalls[node] {
				result = append(result, node)
			}
		}
		return result
	}
	err := search(ctx, store, options, &report, len(sources), forRule, sinks)
	if err != nil {
		return report, err
	}
	err = runQueries(ctx, store, options, &report)
	return report, err
}

func appendOnce(list []string, value string) []string {
	for _, previous := range list {
		if previous == value {
			return list
		}
	}
	return append(list, value)
}

// runQueries runs the ports of Joern's C queries that the options select.
func runQueries(ctx context.Context, store *graph.Graph, options Options, report *Report) error {
	wanted := func(id string) bool {
		for _, rule := range cQueryCatalog {
			if rule.ID == id {
				return options.selected(rule)
			}
		}
		return false
	}
	any := false
	for _, rule := range cQueryCatalog {
		any = any || options.selected(rule)
	}
	if !any {
		return nil
	}
	p, err := newProgram(ctx, store)
	if err != nil {
		return err
	}
	q := &queryRun{ctx: ctx, p: p, taint: options.Taint}
	first, end := store.NodeRange(schema.Call)
	for call := first; call < end; call++ {
		q.calls = append(q.calls, call)
	}
	q.emit = func(rule string, node schema.NodeID) {
		if len(report.Findings) >= options.MaxFindings {
			report.Truncated = true
			report.Reasons = appendOnce(report.Reasons, "findings")
			return
		}
		report.Findings = append(report.Findings, Finding{RuleID: rule, Kind: "call", Source: node, Sink: node, Elements: []Location{location(store, node)}})
	}
	return q.run(wanted)
}
