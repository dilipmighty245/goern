package rpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"goern/cpg/graph"
	"goern/frontend/c"
	"goern/frontend/python"
	"goern/passes"
	"goern/query/taint"
	"goern/scan"
	"goern/semantics"
)

type scanParams struct {
	Source              string   `json:"source"`
	Language            string   `json:"language"`
	Tags                []string `json:"tags"`
	Format              string   `json:"format"`
	Semantics           string   `json:"semantics"`
	Workers             int      `json:"workers"`
	MaxFindings         int      `json:"max_findings"`
	MaxStates           int      `json:"max_states"`
	MaxDepth            int      `json:"max_depth"`
	MaxCallDepth        int      `json:"max_call_depth"`
	ScratchBytes        int64    `json:"scratch_bytes"`
	TimeoutMS           int64    `json:"timeout_ms"`
	IncludeDirs         []string `json:"include"`
	SystemIncludeDirs   []string `json:"isystem"`
	Defines             []string `json:"define"`
	Undefines           []string `json:"undefine"`
	CompilationDatabase string   `json:"compilation_database"`
	IncludeAutoDiscover bool     `json:"with_include_auto_discovery"`
	Compiler            string   `json:"compiler"`
	NoPreprocessor      bool     `json:"no_preprocessor"`
}

func (p scanParams) usesC() bool {
	return len(p.IncludeDirs)+len(p.SystemIncludeDirs)+len(p.Defines)+len(p.Undefines) > 0 ||
		p.CompilationDatabase != "" || p.IncludeAutoDiscover || p.Compiler != "" || p.NoPreprocessor
}

// normalizeLanguage mirrors the command line: C++ is read by the C frontend.
func normalizeLanguage(language string) string {
	selected := strings.ToLower(language)
	switch selected {
	case "cpp", "c++", "cxx", "cc":
		return "c"
	case "py":
		return "python"
	}
	return selected
}

// limitedBuffer fails once it holds more than limit bytes, so an oversized
// SARIF document is abandoned instead of being built in full.
type limitedBuffer struct {
	bytes.Buffer
	limit int64
}

var errBufferLimit = errors.New("response byte limit reached")

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if int64(b.Len()+len(data)) > b.limit {
		return 0, errBufferLimit
	}
	return b.Buffer.Write(data)
}

func handleScan(k *call) (json.RawMessage, error) {
	var params scanParams
	if err := decodeParams(k.params, &params); err != nil {
		return nil, err
	}
	if params.Source == "" {
		return nil, usageError("source is required (a directory or file to parse and scan)")
	}
	if params.Language == "" {
		params.Language = "python"
	}
	if params.Format == "" {
		params.Format = "json"
	}
	selected := normalizeLanguage(params.Language)
	switch selected {
	case "python":
		if !python.Available() {
			return nil, unsupportedError("%v", python.ErrUnavailable)
		}
	case "c":
		if !c.Available() {
			return nil, unsupportedError("%v", c.ErrUnavailable)
		}
	default:
		return nil, unsupportedError("scan language is unsupported; python or c only")
	}
	if params.Format != "json" && params.Format != "sarif" {
		return nil, usageError(`format must be "json" or "sarif"`)
	}
	if params.usesC() && selected != "c" {
		return nil, usageError("the C preprocessor parameters require language c")
	}
	if params.NoPreprocessor && (len(params.IncludeDirs)+len(params.SystemIncludeDirs)+len(params.Defines)+len(params.Undefines) > 0 || params.CompilationDatabase != "" || params.IncludeAutoDiscover) {
		return nil, usageError("no_preprocessor cannot be combined with the other C preprocessor parameters")
	}
	if params.MaxFindings == 0 {
		params.MaxFindings = 200
	}
	if params.MaxStates == 0 {
		params.MaxStates = 100000
	}
	if params.MaxDepth == 0 {
		params.MaxDepth = 256
	}
	if params.MaxCallDepth == 0 {
		params.MaxCallDepth = 8
	}
	if params.ScratchBytes == 0 {
		params.ScratchBytes = min(128<<20, k.conn.cfg.MaxScratchBytes)
	}
	if params.ScratchBytes > k.conn.cfg.MaxScratchBytes {
		return nil, usageError("scratch_bytes is at most %d on this server", k.conn.cfg.MaxScratchBytes)
	}
	options := taint.Options{MaxStates: params.MaxStates, MaxDepth: params.MaxDepth, MaxCallDepth: params.MaxCallDepth, MaxScratchBytes: params.ScratchBytes}
	if err := taint.ValidateOptions(options); err != nil {
		return nil, usageError("%v", err)
	}
	if params.Workers < 0 || params.Workers > 1024 || params.MaxFindings < 1 || params.MaxFindings > 10000 {
		return nil, usageError("invalid workers or max_findings budget")
	}
	ctx, cancel, failure := k.timeoutContext(params.TimeoutMS, 2*time.Minute)
	if failure != nil {
		return nil, failure
	}
	defer cancel()
	var rules *semantics.Set
	if params.Semantics != "" {
		file, err := os.Open(params.Semantics)
		if err != nil {
			return nil, err
		}
		rules, err = semantics.Load(file, strings.TrimPrefix(strings.ToLower(filepath.Ext(params.Semantics)), "."))
		file.Close()
		if err != nil {
			return nil, err
		}
	}
	shared := python.Options{Workers: params.Workers}
	var store *graph.Graph
	var err error
	if selected == "c" {
		store, _, err = c.Parse(ctx, params.Source, c.Options{Options: shared, NoPreprocessor: params.NoPreprocessor, IncludeDirs: params.IncludeDirs,
			SystemIncludeDirs: params.SystemIncludeDirs, Defines: params.Defines, Undefines: params.Undefines,
			CompilationDatabase: params.CompilationDatabase, DiscoverSystemIncludes: params.IncludeAutoDiscover, Compiler: params.Compiler})
	} else {
		store, _, err = python.Parse(ctx, params.Source, shared)
	}
	if err != nil {
		return nil, err
	}
	defer func() { store.Close() }()
	enriched, _, err := passes.Run(ctx, store, passes.Options{Semantics: rules})
	if err != nil {
		return nil, err
	}
	store = enriched
	report, err := scan.Run(ctx, store, scan.Options{Taint: options, MaxFindings: params.MaxFindings, Tags: params.Tags})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := k.conn.cfg.MaxResponseBytes - 4096
	if params.Format == "sarif" {
		buffer := &limitedBuffer{limit: limit}
		if err := scan.WriteSARIF(buffer, store, report, k.conn.cfg.Version); err != nil {
			if errors.Is(err, errBufferLimit) {
				return nil, newError(CodeTooLarge, 2, "too_large", "the SARIF document exceeds %d bytes; lower max_findings (a SARIF log cannot be clipped)", limit)
			}
			return nil, err
		}
		return marshalResult(map[string]any{"format": "sarif", "sarif": json.RawMessage(bytes.TrimSpace(buffer.Bytes()))})
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return nil, err
	}
	if int64(len(encoded)) > limit {
		return nil, newError(CodeTooLarge, 2, "too_large", "the report exceeds %d bytes; lower max_findings", limit)
	}
	return marshalResult(map[string]any{"format": "json", "report": json.RawMessage(encoded)})
}
