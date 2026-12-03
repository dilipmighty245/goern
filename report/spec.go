// Package report joins dependency facts, an advisory snapshot, a jar method index and the
// code property graph's flow queries into the Joern guide's dependency-flow report.
package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
	"goern/cpg/schema"
	"goern/query/taint"
)

const (
	maxSpecBytes  = 1 << 20
	maxSpecItems  = 64
	maxRegexBytes = 1024
	maxBindings   = 16
	maxCoordinate = 256
)

type Component struct {
	Group    string `json:"group" yaml:"group"`
	Artifact string `json:"artifact" yaml:"artifact"`
}

type VulnerableMethod struct {
	Class  string `json:"class" yaml:"class"`
	Method string `json:"method" yaml:"method"`
}

type Source struct {
	Kind      string `json:"kind" yaml:"kind"`
	Name      string `json:"name,omitempty" yaml:"name,omitempty"`
	CodeRegex string `json:"code_regex,omitempty" yaml:"code_regex,omitempty"`
}

type Sink struct {
	FullNameRegex string `json:"full_name_regex" yaml:"full_name_regex"`
	Label         string `json:"label" yaml:"label"`
	// RequiresBinding lists group:artifact coordinates; the sink only reaches the component when one of them
	// is on the runtime classpath (an SLF4J facade call reaches Log4j Core only through a Log4j binding).
	RequiresBinding []string `json:"requires_binding,omitempty" yaml:"requires_binding,omitempty"`
}

// Budgets are the flow-query budgets; zero means the default.
type Budgets struct {
	MaxStates       int   `json:"max_states,omitempty" yaml:"max_states,omitempty"`
	MaxDepth        int   `json:"max_depth,omitempty" yaml:"max_depth,omitempty"`
	MaxCallDepth    int   `json:"max_call_depth,omitempty" yaml:"max_call_depth,omitempty"`
	MaxPaths        int   `json:"max_paths,omitempty" yaml:"max_paths,omitempty"`
	MaxScratchBytes int64 `json:"scratch_bytes,omitempty" yaml:"scratch_bytes,omitempty"`
	// BatchSize searches the sink arguments of a label in batches of this many, each with its own
	// max_states and max_paths; zero uses one shared budget.
	BatchSize int `json:"batch_size,omitempty" yaml:"batch_size,omitempty"`
}

type Spec struct {
	CVE               string             `json:"cve" yaml:"cve"`
	Component         Component          `json:"component" yaml:"component"`
	VulnerableMethods []VulnerableMethod `json:"vulnerable_methods,omitempty" yaml:"vulnerable_methods,omitempty"`
	Sources           []Source           `json:"sources" yaml:"sources"`
	Sinks             []Sink             `json:"sinks" yaml:"sinks"`
	Flow              Budgets            `json:"flow,omitempty" yaml:"flow,omitempty"`
}

// LoadSpec reads a JSON (.json) or YAML (.yaml, .yml) spec file.
func LoadSpec(path string) (Spec, error) {
	info, err := os.Stat(path)
	if err != nil {
		return Spec{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxSpecBytes {
		return Spec{}, fmt.Errorf("report: spec %s is not a regular file of at most %d bytes", path, maxSpecBytes)
	}
	file, err := os.Open(path)
	if err != nil {
		return Spec{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxSpecBytes+1))
	if err != nil {
		return Spec{}, err
	}
	return ParseSpec(path, data)
}

// ParseSpec decodes and validates a spec; name selects the format by extension.
func ParseSpec(name string, data []byte) (Spec, error) {
	var spec Spec
	switch strings.ToLower(filepath.Ext(name)) {
	case ".json":
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&spec); err != nil {
			return Spec{}, fmt.Errorf("report: spec %s: %w", name, err)
		}
	case ".yaml", ".yml":
		decoder := yaml.NewDecoder(bytes.NewReader(data))
		decoder.KnownFields(true)
		if err := decoder.Decode(&spec); err != nil {
			return Spec{}, fmt.Errorf("report: spec %s: %w", name, err)
		}
	default:
		return Spec{}, fmt.Errorf("report: spec %s must end in .json, .yaml or .yml", name)
	}
	if err := spec.Validate(); err != nil {
		return Spec{}, fmt.Errorf("report: spec %s: %w", name, err)
	}
	return spec, nil
}

func checkRegex(field, expression string) error {
	if len(expression) > maxRegexBytes {
		return fmt.Errorf("%s is longer than %d bytes", field, maxRegexBytes)
	}
	if _, err := regexp.Compile(expression); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

func (spec Spec) Validate() error {
	if spec.CVE == "" || spec.Component.Group == "" || spec.Component.Artifact == "" {
		return fmt.Errorf("cve and component group and artifact are required")
	}
	if len(spec.Sources) == 0 || len(spec.Sinks) == 0 {
		return fmt.Errorf("at least one source and one sink are required")
	}
	if len(spec.Sources) > maxSpecItems || len(spec.Sinks) > maxSpecItems || len(spec.VulnerableMethods) > maxSpecItems {
		return fmt.Errorf("more than %d sources, sinks or vulnerable methods", maxSpecItems)
	}
	for index, source := range spec.Sources {
		if _, ok := schema.ParseNodeKind(strings.ToUpper(source.Kind)); !ok {
			return fmt.Errorf("sources[%d]: invalid kind %q", index, source.Kind)
		}
		if source.Name == "" && source.CodeRegex == "" {
			return fmt.Errorf("sources[%d]: name or code_regex is required", index)
		}
		if err := checkRegex(fmt.Sprintf("sources[%d].code_regex", index), source.CodeRegex); err != nil {
			return err
		}
	}
	for index, sink := range spec.Sinks {
		if sink.FullNameRegex == "" || sink.Label == "" {
			return fmt.Errorf("sinks[%d]: full_name_regex and label are required", index)
		}
		if err := checkRegex(fmt.Sprintf("sinks[%d].full_name_regex", index), sink.FullNameRegex); err != nil {
			return err
		}
	}
	for index, sink := range spec.Sinks {
		if len(sink.RequiresBinding) > maxBindings {
			return fmt.Errorf("sinks[%d].requires_binding has more than %d entries", index, maxBindings)
		}
		for entry, coordinate := range sink.RequiresBinding {
			group, artifact, ok := strings.Cut(coordinate, ":")
			if !ok || group == "" || artifact == "" || strings.Contains(artifact, ":") || len(coordinate) > maxCoordinate {
				return fmt.Errorf("sinks[%d].requires_binding[%d]: want group:artifact of at most %d bytes", index, entry, maxCoordinate)
			}
		}
	}
	for index, method := range spec.VulnerableMethods {
		if method.Class == "" || method.Method == "" {
			return fmt.Errorf("vulnerable_methods[%d]: class and method are required", index)
		}
	}
	return taint.ValidateOptions(spec.Flow.options())
}

func (budgets Budgets) options() taint.Options {
	options := taint.Options{MaxStates: 100000, MaxDepth: 256, MaxCallDepth: 8, MaxPaths: 200, MaxScratchBytes: 128 << 20}
	for _, field := range []struct {
		value int
		into  *int
	}{{budgets.MaxStates, &options.MaxStates}, {budgets.MaxDepth, &options.MaxDepth}, {budgets.MaxCallDepth, &options.MaxCallDepth}, {budgets.MaxPaths, &options.MaxPaths}} {
		if field.value != 0 {
			*field.into = field.value
		}
	}
	if budgets.MaxScratchBytes != 0 {
		options.MaxScratchBytes = budgets.MaxScratchBytes
	}
	options.BatchSize = budgets.BatchSize
	return options
}
