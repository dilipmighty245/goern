//go:build cgo

package scan_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"goern/cpg/graph"
	"goern/frontend"
	"goern/frontend/c"
	"goern/frontend/python"
	"goern/passes"
	"goern/scan"
)

// The official SARIF 2.1.0 schema (testdata/sarif-schema-2.1.0.json, fetched from
// https://raw.githubusercontent.com/oasis-tcs/sarif-spec/main/sarif-2.1/schema/sarif-schema-2.1.0.json, JSON Schema
// draft-04) is the oracle. This is a validator for exactly the keywords that schema uses: $ref, type, properties,
// additionalProperties, required, items, enum, minimum, maximum, minItems, uniqueItems, pattern, format (uri,
// uri-reference, date-time), anyOf and oneOf. validatorCoversSchema fails if the schema starts to use another keyword.

var supportedKeywords = map[string]bool{
	"$ref": true, "$schema": true, "id": true, "title": true, "description": true, "default": true, "type": true,
	"properties": true, "additionalProperties": true, "required": true, "items": true, "enum": true, "minimum": true,
	"maximum": true, "minItems": true, "uniqueItems": true, "pattern": true, "format": true, "anyOf": true, "oneOf": true,
	"definitions": true,
}

type schemaValidator struct{ root map[string]any }

func loadSarifSchema(tester testing.TB) *schemaValidator {
	data, err := os.ReadFile(filepath.Join("testdata", "sarif-schema-2.1.0.json"))
	if err != nil {
		tester.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		tester.Fatal(err)
	}
	return &schemaValidator{root}
}

// keywordsOutsideProperties lists the schema keywords in use, skipping the names of properties and definitions.
func keywordsOutsideProperties(node any, found map[string]bool) {
	switch typed := node.(type) {
	case map[string]any:
		for key, value := range typed {
			switch key {
			case "properties", "definitions":
				for _, child := range value.(map[string]any) {
					keywordsOutsideProperties(child, found)
				}
			case "enum", "required", "default":
				found[key] = true
			default:
				found[key] = true
				keywordsOutsideProperties(value, found)
			}
		}
	case []any:
		for _, child := range typed {
			keywordsOutsideProperties(child, found)
		}
	}
}

func TestValidatorCoversTheSarifSchema(tester *testing.T) {
	found := map[string]bool{}
	keywordsOutsideProperties(loadSarifSchema(tester).root, found)
	var unsupported []string
	for keyword := range found {
		if !supportedKeywords[keyword] {
			unsupported = append(unsupported, keyword)
		}
	}
	sort.Strings(unsupported)
	if len(unsupported) > 0 {
		tester.Fatalf("the schema uses keywords the test validator does not implement: %v", unsupported)
	}
}

func (v *schemaValidator) resolve(reference string) (map[string]any, error) {
	if !strings.HasPrefix(reference, "#/") {
		return nil, fmt.Errorf("unsupported $ref %q", reference)
	}
	var node any = v.root
	for _, part := range strings.Split(reference[2:], "/") {
		object, ok := node.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("bad $ref %q", reference)
		}
		node = object[part]
	}
	result, ok := node.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("unresolved $ref %q", reference)
	}
	return result, nil
}

func typeMatches(name string, value any) bool {
	switch name {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	case "number":
		_, ok := value.(float64)
		return ok
	case "integer":
		number, ok := value.(float64)
		return ok && number == float64(int64(number))
	}
	return false
}

var uuidLike = regexp.MustCompile(`^[0-9a-fA-F]{8}-`)

func formatOK(format, value string) bool {
	switch format {
	case "date-time":
		_, err := time.Parse(time.RFC3339, value)
		return err == nil
	case "uri":
		parsed, err := url.Parse(value)
		return err == nil && parsed.Scheme != ""
	case "uri-reference":
		// RFC 3986: no space, backslash or other character a URI cannot carry, and valid percent escapes.
		if _, err := url.Parse(value); err != nil {
			return false
		}
		for _, r := range value {
			if r > 0x7e || r <= 0x20 || strings.ContainsRune(`\^`+"`"+`{}|"<>`, r) {
				return false
			}
		}
		return !regexp.MustCompile(`%($|[^0-9a-fA-F]|[0-9a-fA-F]($|[^0-9a-fA-F]))`).MatchString(value)
	}
	return true
}

// validate returns the violations of value against schema, each with the JSON path.
func (v *schemaValidator) validate(schema map[string]any, value any, path string) []string {
	var problems []string
	if reference, ok := schema["$ref"].(string); ok {
		target, err := v.resolve(reference)
		if err != nil {
			return []string{path + ": " + err.Error()}
		}
		return v.validate(target, value, path)
	}
	if want, ok := schema["type"]; ok {
		var names []string
		switch typed := want.(type) {
		case string:
			names = []string{typed}
		case []any:
			for _, name := range typed {
				names = append(names, name.(string))
			}
		}
		matched := false
		for _, name := range names {
			matched = matched || typeMatches(name, value)
		}
		if !matched {
			return []string{fmt.Sprintf("%s: type %v, got %T", path, names, value)}
		}
	}
	if options, ok := schema["enum"].([]any); ok {
		found := false
		for _, option := range options {
			found = found || fmt.Sprint(option) == fmt.Sprint(value)
		}
		if !found {
			problems = append(problems, fmt.Sprintf("%s: %v is not one of %v", path, value, options))
		}
	}
	switch typed := value.(type) {
	case float64:
		if minimum, ok := schema["minimum"].(float64); ok && typed < minimum {
			problems = append(problems, fmt.Sprintf("%s: %v below minimum %v", path, typed, minimum))
		}
		if maximum, ok := schema["maximum"].(float64); ok && typed > maximum {
			problems = append(problems, fmt.Sprintf("%s: %v above maximum %v", path, typed, maximum))
		}
	case string:
		if pattern, ok := schema["pattern"].(string); ok && !regexp.MustCompile(pattern).MatchString(typed) {
			problems = append(problems, fmt.Sprintf("%s: %q does not match %s", path, typed, pattern))
		}
		if format, ok := schema["format"].(string); ok && !formatOK(format, typed) {
			problems = append(problems, fmt.Sprintf("%s: %q is not a valid %s", path, typed, format))
		}
	case []any:
		if minimum, ok := schema["minItems"].(float64); ok && float64(len(typed)) < minimum {
			problems = append(problems, fmt.Sprintf("%s: %d items, at least %v required", path, len(typed), minimum))
		}
		if unique, _ := schema["uniqueItems"].(bool); unique {
			seen := map[string]bool{}
			for _, item := range typed {
				encoded, _ := json.Marshal(item)
				if seen[string(encoded)] {
					problems = append(problems, fmt.Sprintf("%s: duplicate item %s", path, encoded))
				}
				seen[string(encoded)] = true
			}
		}
		if items, ok := schema["items"].(map[string]any); ok {
			for position, item := range typed {
				problems = append(problems, v.validate(items, item, fmt.Sprintf("%s[%d]", path, position))...)
			}
		}
	case map[string]any:
		if required, ok := schema["required"].([]any); ok {
			for _, name := range required {
				if _, present := typed[name.(string)]; !present {
					problems = append(problems, fmt.Sprintf("%s: missing required %q", path, name))
				}
			}
		}
		properties, _ := schema["properties"].(map[string]any)
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if child, ok := properties[key].(map[string]any); ok {
				problems = append(problems, v.validate(child, typed[key], path+"."+key)...)
				continue
			}
			switch extra := schema["additionalProperties"].(type) {
			case bool:
				if !extra {
					problems = append(problems, fmt.Sprintf("%s: unexpected property %q", path, key))
				}
			case map[string]any:
				problems = append(problems, v.validate(extra, typed[key], path+"."+key)...)
			}
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf"} {
		options, ok := schema[keyword].([]any)
		if !ok {
			continue
		}
		matches := 0
		for _, option := range options {
			if len(v.validate(option.(map[string]any), value, path)) == 0 {
				matches++
			}
		}
		if matches == 0 || keyword == "oneOf" && matches != 1 {
			problems = append(problems, fmt.Sprintf("%s: %d of the %s alternatives match", path, matches, keyword))
		}
	}
	return problems
}

func validateSarif(tester testing.TB, document []byte) {
	tester.Helper()
	validator := loadSarifSchema(tester)
	var value any
	if err := json.Unmarshal(document, &value); err != nil {
		tester.Fatalf("not JSON: %v", err)
	}
	if problems := validator.validate(validator.root, value, "$"); len(problems) > 0 {
		if len(problems) > 12 {
			problems = problems[:12]
		}
		tester.Fatalf("SARIF violates the 2.1.0 schema:\n  %s\n%s", strings.Join(problems, "\n  "), document)
	}
}

func TestValidatorRejectsInvalidSarif(tester *testing.T) {
	validator := loadSarifSchema(tester)
	for name, document := range map[string]string{
		"no version":        `{"runs": []}`,
		"zero line":         `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"x"}},"results":[{"message":{"text":"m"},"locations":[{"physicalLocation":{"region":{"startLine":0}}}]}]}]}`,
		"backslash uri":     `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"x"}},"artifacts":[{"location":{"uri":"a\\b.py"}}]}]}`,
		"bad level":         `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"x"}},"results":[{"message":{"text":"m"},"level":"high"}]}]}`,
		"empty thread flow": `{"version":"2.1.0","runs":[{"tool":{"driver":{"name":"x"}},"results":[{"message":{"text":"m"},"codeFlows":[{"threadFlows":[{"locations":[]}]}]}]}]}`,
	} {
		var value any
		if err := json.Unmarshal([]byte(document), &value); err != nil {
			tester.Fatal(err)
		}
		if len(validator.validate(validator.root, value, "$")) == 0 {
			tester.Errorf("%s: the validator accepted an invalid document", name)
		}
	}
}

type sarifScan struct {
	name    string
	files   map[string]string
	c       bool
	options scan.Options
	// wantResults is the least number of results; zero means none are required.
	wantResults int
	wantZero    bool
}

func scanFiles(tester *testing.T, test sarifScan) ([]byte, scan.Report) {
	root := tester.TempDir()
	for name, code := range test.files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			tester.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
			tester.Skipf("cannot create %q here: %v", name, err)
		}
	}
	var base *graph.Graph
	var err error
	if test.c {
		base, _, err = c.Parse(context.Background(), root, c.Options{Options: frontend.Options{Workers: 1}})
	} else {
		base, _, err = python.Parse(context.Background(), root, python.Options{Workers: 1})
	}
	if err != nil {
		tester.Fatal(err)
	}
	store, _, err := passes.Run(context.Background(), base, passes.Options{})
	if err != nil {
		base.Close()
		tester.Fatal(err)
	}
	tester.Cleanup(func() { store.Close() })
	report, err := scan.Run(context.Background(), store, test.options)
	if err != nil {
		tester.Fatal(err)
	}
	var output bytes.Buffer
	if err := scan.WriteSARIF(&output, store, report, "test"); err != nil {
		tester.Fatal(err)
	}
	return output.Bytes(), report
}

const pythonFindings = "import subprocess\ndef handler(request):\n    value = request.form.get('q')\n    subprocess.Popen(value, shell=True)\n    eval(value)\n"
const cFindings = "void f(char *dst) {\n    char *v = getenv(\"X\");\n    strcpy(dst, v);\n    gets(dst);\n}\n"

func TestScanOutputValidatesAgainstTheSarifSchema(tester *testing.T) {
	for _, test := range []sarifScan{
		{name: "python findings", files: map[string]string{"app.py": pythonFindings}, wantResults: 2},
		{name: "python no findings", files: map[string]string{"app.py": "def f():\n    return 1\n"}, wantZero: true},
		{name: "python truncated", files: map[string]string{"app.py": pythonFindings}, options: scan.Options{MaxFindings: 1}, wantResults: 1},
		{name: "python unicode and space in the path", files: map[string]string{"données/résumé de test.py": pythonFindings}, wantResults: 2},
		{name: "python percent and hash in the path", files: map[string]string{"a%b#c/x y.py": pythonFindings}, wantResults: 2},
		{name: "python backslash in a file name (a Windows-style path)", files: map[string]string{"dir\\sub\\app.py": pythonFindings}, wantResults: 2},
		{name: "python nested directories", files: map[string]string{"pkg/sub/app.py": pythonFindings}, wantResults: 2},
		{name: "c findings", c: true, files: map[string]string{"sample.c": cFindings}, wantResults: 1},
		{name: "c no findings", c: true, files: map[string]string{"sample.c": "int f(void) { return 1; }\n"}, wantZero: true},
		{name: "c truncated", c: true, files: map[string]string{"sample.c": cFindings}, options: scan.Options{MaxFindings: 1}, wantResults: 1},
		{name: "c unicode path", c: true, files: map[string]string{"quellen/größe.c": cFindings}, wantResults: 1},
		{name: "c backslash in a file name", c: true, files: map[string]string{"dir\\sample.c": cFindings}, wantResults: 1},
		{name: "c all rules", c: true, files: map[string]string{"sample.c": cFindings}, options: scan.Options{Tags: []string{"all"}}, wantResults: 1},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			document, report := scanFiles(tester, test)
			var parsed struct {
				Runs []struct {
					Results []json.RawMessage `json:"results"`
				} `json:"runs"`
			}
			if err := json.Unmarshal(document, &parsed); err != nil {
				tester.Fatal(err)
			}
			count := len(parsed.Runs[0].Results)
			if test.wantZero && count != 0 || count < test.wantResults {
				tester.Fatalf("%d results (report %d), expected %d or more (zero: %v)", count, len(report.Findings), test.wantResults, test.wantZero)
			}
			if test.options.MaxFindings > 0 && !report.Truncated {
				tester.Fatal("the scan was not truncated")
			}
			validateSarif(tester, document)
		})
	}
}
