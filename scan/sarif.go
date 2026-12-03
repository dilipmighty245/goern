package scan

import (
	"encoding/json"
	"io"
	"net/url"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type sarifText struct {
	Text string `json:"text"`
}
type sarifRegion struct {
	StartLine   uint32 `json:"startLine"`
	StartColumn uint32 `json:"startColumn,omitempty"`
}
type sarifArtifact struct {
	URI string `json:"uri"`
}
type sarifPhysical struct {
	Artifact sarifArtifact `json:"artifactLocation"`
	Region   sarifRegion   `json:"region"`
}
type sarifLocation struct {
	Physical sarifPhysical `json:"physicalLocation"`
}
type sarifThreadLocation struct {
	Location sarifLocation `json:"location"`
}
type sarifThread struct {
	Locations []sarifThreadLocation `json:"locations"`
}
type sarifCodeFlow struct {
	Threads []sarifThread `json:"threadFlows"`
}
type sarifResult struct {
	RuleID     string          `json:"ruleId"`
	Level      string          `json:"level"`
	Message    sarifText       `json:"message"`
	Locations  []sarifLocation `json:"locations"`
	CodeFlows  []sarifCodeFlow `json:"codeFlows"`
	Properties map[string]any  `json:"properties"`
}

// WriteSARIF emits SARIF 2.1.0 with code-flow evidence and explicit coverage
// properties. Native parsing/analysis errors are returned by the caller before
// invoking this function; they must never become an empty successful report.
func WriteSARIF(writer io.Writer, store *graph.Graph, report Report, version string) error {
	type descriptor struct {
		ID          string         `json:"id"`
		Name        string         `json:"name"`
		Description sarifText      `json:"shortDescription"`
		Properties  map[string]any `json:"properties"`
	}
	rules := make([]descriptor, 0, len(catalog))
	descriptions := make(map[string]string)
	for _, rule := range catalog {
		if rule.Language != report.Language {
			continue
		}
		rules = append(rules, descriptor{rule.ID, rule.Name, sarifText{rule.Description}, map[string]any{"tags": []string{"security", rule.CWE}}})
		descriptions[rule.ID] = rule.Description
	}
	location := func(node schema.NodeID) sarifLocation {
		filename := store.String(node, schema.Filename)
		uri := (&url.URL{Path: filename}).EscapedPath()
		return sarifLocation{sarifPhysical{sarifArtifact{uri}, sarifRegion{max(1, store.Uint(node, schema.LineNumber)), store.Uint(node, schema.ColumnNumber)}}}
	}
	results := make([]sarifResult, 0, len(report.Findings))
	for _, finding := range report.Findings {
		thread := sarifThread{}
		if finding.Kind == "call" {
			thread.Locations = append(thread.Locations, sarifThreadLocation{location(finding.Sink)})
		}
		for _, node := range finding.Path.Nodes {
			thread.Locations = append(thread.Locations, sarifThreadLocation{location(node)})
		}
		results = append(results, sarifResult{finding.RuleID, "warning", sarifText{message(finding, descriptions[finding.RuleID])}, []sarifLocation{location(finding.Sink)}, []sarifCodeFlow{{[]sarifThread{thread}}}, map[string]any{"status": "candidate", "uncertainCalls": finding.Path.UncertainCalls}})
	}
	// Dictionaries here are output-only SARIF records, never graph storage.
	output := map[string]any{"$schema": "https://json.schemastore.org/sarif-2.1.0.json", "version": "2.1.0", "runs": []any{map[string]any{"tool": map[string]any{"driver": map[string]any{"name": "Goern", "version": version, "rules": rules}}, "results": results, "properties": map[string]any{"coverage": report.Coverage, "truncated": report.Truncated, "truncationReasons": report.Reasons, "overlay": report.Overlay}}}}
	return json.NewEncoder(writer).Encode(output)
}

func message(finding Finding, description string) string {
	if finding.Kind == "call" {
		return description
	}
	return "Possible value flow: " + description
}
