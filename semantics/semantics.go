// Package semantics loads bounded, explicit flow summaries: which input
// positions (receiver 0, arguments 1..N, any explicit argument) reach which output
// (the return value -1, or the receiver or an argument by position, as in Joern's
// (from, to) mappings). Empty flows suppress return taint for that function; they
// do not establish safety for a particular vulnerability category or suppress
// body-side sinks.
package semantics

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"

	"go.yaml.in/yaml/v3"
)

const MaxBytes = 1 << 20

// AnyArgument as a source stands for every explicit argument of the call, the
// positional and the keyword ones; the receiver (0) is not included.
const AnyArgument int32 = -2

type Flow struct {
	From int32 `json:"from" yaml:"from"`
	To   int32 `json:"to" yaml:"to"`
}
type Function struct {
	Name    string `json:"name" yaml:"name"`
	Regex   bool   `json:"regex,omitempty" yaml:"regex,omitempty"`
	Flows   []Flow `json:"flows" yaml:"flows"`
	pattern *regexp.Regexp
}
type document struct {
	Version   int        `json:"version" yaml:"version"`
	Functions []Function `json:"functions" yaml:"functions"`
}
type Set struct {
	functions []Function
	digest    string
}

func Load(reader io.Reader, format string) (*Set, error) {
	data, err := io.ReadAll(io.LimitReader(reader, MaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxBytes {
		return nil, fmt.Errorf("semantics: input exceeds %d bytes", MaxBytes)
	}
	var result document
	switch format {
	case "json":
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&result); err != nil {
			return nil, fmt.Errorf("semantics: %w", err)
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return nil, fmt.Errorf("semantics: expected exactly one document")
		}
	case "yaml", "yml":
		var tree yaml.Node
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		if err := decoder.Decode(&tree); err != nil {
			return nil, fmt.Errorf("semantics: %w", err)
		}
		nodes := 0
		var validate func(*yaml.Node, int) error
		validate = func(node *yaml.Node, depth int) error {
			nodes++
			if depth > 32 || nodes > 32768 {
				return fmt.Errorf("semantics: YAML structure budget exceeded")
			}
			if node.Kind == yaml.AliasNode || node.Anchor != "" {
				return fmt.Errorf("semantics: YAML anchors and aliases are unsupported")
			}
			for _, child := range node.Content {
				if err := validate(child, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if err := validate(&tree, 0); err != nil {
			return nil, err
		}
		decoder = yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(&result); err != nil {
			return nil, fmt.Errorf("semantics: %w", err)
		}
		var extra yaml.Node
		if err := decoder.Decode(&extra); err != io.EOF {
			return nil, fmt.Errorf("semantics: expected exactly one document")
		}
	default:
		return nil, fmt.Errorf("semantics: format must be json or yaml")
	}
	if result.Version != 1 || len(result.Functions) > 1024 {
		return nil, fmt.Errorf("semantics: require version 1 and at most 1024 functions")
	}
	seen := make(map[string]bool)
	for position := range result.Functions {
		function := &result.Functions[position]
		if function.Name == "" || len(function.Name) > 4096 || len(function.Flows) > 256 {
			return nil, fmt.Errorf("semantics: invalid function at %d", position)
		}
		key := fmt.Sprintf("%t:%s", function.Regex, function.Name)
		if seen[key] {
			return nil, fmt.Errorf("semantics: duplicate function %q", function.Name)
		}
		seen[key] = true
		if function.Regex {
			function.pattern, err = regexp.Compile(function.Name)
			if err != nil {
				return nil, fmt.Errorf("semantics: regex: %w", err)
			}
		}
		for _, flow := range function.Flows {
			if (flow.From < 0 && flow.From != AnyArgument) || flow.From > 256 || flow.To < -1 || flow.To > 256 {
				return nil, fmt.Errorf("semantics: supported mappings are input 0..256 or -2 (any argument) to return -1 or position 0..256")
			}
		}
	}
	canonical, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canonical)
	return &Set{functions: result.Functions, digest: hex.EncodeToString(sum[:])}, nil
}
func (set *Set) Digest() string {
	if set == nil || set.digest == "" {
		return "none"
	}
	return set.digest
}

// Match uses the first matching rule in file order. Full names are preferred;
// unqualified names allow deliberate summaries of unresolved external calls.
// The returned flow slice is borrowed and must not be modified.
func (set *Set) Match(fullName, name string) ([]Flow, bool) {
	if set == nil {
		return nil, false
	}
	for _, function := range set.functions {
		if function.Regex {
			if function.pattern.MatchString(fullName) || function.pattern.MatchString(name) {
				return function.Flows, true
			}
		} else if function.Name == fullName || function.Name == name {
			return function.Flows, true
		}
	}
	return nil, false
}

// mutators are the container methods whose effect on the receiver is known and
// whose result is None. Values flow into the receiver and not into each other.
var mutators = []Function{
	{Name: "append", Flows: []Flow{{AnyArgument, 0}}},
	{Name: "appendleft", Flows: []Flow{{AnyArgument, 0}}},
	{Name: "extend", Flows: []Flow{{AnyArgument, 0}}},
	{Name: "extendleft", Flows: []Flow{{AnyArgument, 0}}},
	{Name: "add", Flows: []Flow{{AnyArgument, 0}}},
	{Name: "update", Flows: []Flow{{AnyArgument, 0}}},
	{Name: "insert", Flows: []Flow{{2, 0}}},
	{Name: "__setitem__", Flows: []Flow{{2, 0}}},
	{Name: "setdefault", Flows: []Flow{{2, 0}, {2, -1}, {0, -1}}},
}

// Defaults is the built-in set of Python container mutators. It matches by
// unqualified name and is meant only for method calls that resolve to no analyzed
// code: the receiver's class is then unknown, so the summary is an assumption
// that it is a builtin container, and the call stays reported as unresolved. A
// loaded rule set takes precedence over it.
func Defaults() *Set {
	functions := append([]Function(nil), mutators...)
	canonical, _ := json.Marshal(document{Version: 1, Functions: functions})
	sum := sha256.Sum256(canonical)
	return &Set{functions: functions, digest: hex.EncodeToString(sum[:])}
}
