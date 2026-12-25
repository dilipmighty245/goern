// Package passes builds deterministic Python semantic overlays over immutable
// snapshots. A successful Run consumes its input graph; errors leave it owned
// and readable by the caller, with no partially applied overlay.
package passes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
	"goern/internal/analysis"
	"goern/semantics"
)

const Version = 1
const UnknownCall uint8 = 1
const ModeledCall uint8 = 2

// NameModeledCall marks an unresolved call whose effect comes from the built-in
// name-based mutator summaries. It is set together with UnknownCall: the call is
// still unresolved, only its effect on its arguments is summarized.
const NameModeledCall uint8 = 4

// HeapEdgePrefix starts the property of every REACHING_DEF edge that carries a
// value through a field write into a read of that field in another method. The
// remainder of the property is the field name. These edges do not follow the
// local reaching-definition order, so a taint traversal that crosses one has no
// call context left (see doc/python-analysis.md, heap-write flow).
const HeapEdgePrefix = "heap:"

// AssumedEdge is the property of every REACHING_DEF edge that rests on Joern's
// call-site assumption: an unresolved call that no summary describes may have
// stored one argument into another. A search can prefer paths without them.
const AssumedEdge = "assumed"

// IsAssumedEdge reports whether a REACHING_DEF edge property marks an assumed argument flow.
func IsAssumedEdge(property string) bool { return property == AssumedEdge }

// IsHeapEdge reports whether a REACHING_DEF edge property marks a heap-write edge.
func IsHeapEdge(property string) bool { return strings.HasPrefix(property, HeapEdgePrefix) }

type Options struct {
	Semantics *semantics.Set
	// MaxMethodBytes caps dense reaching-definition scratch for a single method.
	MaxMethodBytes int64
	MaxEdges       uint32
	// Diagnose, when set, receives the reason for every parameter whose classes
	// are unknown. It does not change the overlay.
	Diagnose func(ParameterDiagnosis)
	// NoDefaultSemantics disables the built-in container mutator summaries, so
	// every unresolved call keeps the assumption that its arguments flow into each
	// other.
	NoDefaultSemantics bool
	// NoArgumentAssumption drops Joern's assumption that an unresolved call, which
	// no summary describes, may have stored each argument into the receiver and
	// the other arguments. Modeled flows (summaries, out-parameters) and the
	// argument to result flow of an unresolved call remain.
	NoArgumentAssumption bool
	// MaxCandidates caps how many classes one expression may stand for (and how
	// many methods one self call may run); a larger set is unknown. Zero means 8,
	// the largest accepted value is 64. A call gets at most this many CALL edges.
	MaxCandidates int
}
type Report struct {
	UnknownConstructs                                         uint32 `json:"unknown_constructs"`
	IndirectCallsResolved                                     uint32 `json:"indirect_calls_resolved,omitempty"`
	IndirectCallsUnresolved                                   uint32 `json:"indirect_calls_unresolved,omitempty"`
	SyntaxErrors                                              uint32 `json:"syntax_errors,omitempty"`
	SemanticsDigest                                           string `json:"semantics_sha256"`
	DefaultSemanticsDigest                                    string `json:"default_semantics_sha256"`
	ArgumentAssumption                                        bool   `json:"argument_assumption"`
	Version                                                   int    `json:"version"`
	Language                                                  string `json:"language"`
	Methods                                                   int    `json:"methods"`
	ResolvedCalls, UnresolvedCalls                            int
	HeapFieldsLinked, HeapFieldsSkipped                       int
	PropertyReadsLinked, PropertyStoresLinked                 int
	MaxCandidates                                             int
	CandidateCapHits, LargestDroppedUnion, SelfCallOverflows  int
	CFGEdges, REFEdges, CallEdges, CDGEdges, ReachingDefEdges uint32
	DominateEdges, PostDominateEdges                          uint32
	InheritsFromEdges                                         uint32
	AliasOfEdges                                              uint32
	EvalTypeEdges                                             uint32   `json:"eval_type_edges,omitempty"`
	ExternalMethodStubs                                       uint32   `json:"external_method_stubs,omitempty"`
	ExternalTypeDeclStubs                                     uint32   `json:"external_type_decl_stubs,omitempty"`
	TypeNodes                                                 uint32   `json:"type_nodes,omitempty"`
	QualifiedTypeNames                                        uint32   `json:"qualified_type_names,omitempty"`
	Limitations                                               []string `json:"limitations"`
}
type Provenance struct {
	Format  string   `json:"format"`
	Version int      `json:"version"`
	Passes  []string `json:"passes"`
	Report  Report   `json:"report"`
}
type runner struct {
	ctx   context.Context
	store *graph.Graph
	index *analysis.Index
	cpp   *cppLinker
	java  *javaLinker
	// callTypes are the return types the linker gave to calls whose own type was ANY; the base graph
	// still says ANY, so the passes that read types consult it.
	callTypes map[schema.NodeID]string
	overlay   *graph.OverlayBuilder
	options   Options
	report    Report
	refs      []schema.NodeID
	callees   analysis.Relation
	resolve   *resolver
	defaults  *semantics.Set
	// language is the metadata language of the graph: languagePython or languageC.
	language string
	cfg      analysis.Relation
	added    uint32
	err      error
}

func Run(ctx context.Context, base *graph.Graph, options Options) (*graph.Graph, Report, error) {
	report := Report{Version: Version, Language: "PYTHONSRC", SemanticsDigest: options.Semantics.Digest(), DefaultSemanticsDigest: "none", ArgumentAssumption: !options.NoArgumentAssumption}
	if !options.NoDefaultSemantics {
		report.DefaultSemanticsDigest = semantics.Defaults().Digest()
	}
	fail := func(err error) (*graph.Graph, Report, error) { return nil, report, err }
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	metadata, end := base.NodeRange(schema.MetaData)
	if metadata == end {
		return fail(fmt.Errorf("passes: semantic overlays require a Python, C, Go, Java or JavaScript AST"))
	}
	language := base.String(metadata, schema.Language)
	if language != languagePython && language != languageC && language != languageGo && language != languageJava && language != languageJS {
		return fail(fmt.Errorf("passes: semantic overlays require a Python, C, Go, Java or JavaScript AST"))
	}
	report.Language = language
	if language == languageGo {
		// Joern has no default semantics for Go calls, and the built-in summaries name
		// Python container methods: a Go method called add or update is an ordinary
		// call. Loaded rules still apply.
		options.NoDefaultSemantics = true
		report.DefaultSemanticsDigest = "none"
	}
	if language == languageJS {
		// Joern has no default semantics for JavaScript calls, and the built-in summaries name
		// Python container methods. Loaded rules still apply.
		options.NoDefaultSemantics = true
		report.DefaultSemanticsDigest = "none"
	}
	if language == languageJava {
		// The built-in mutator summaries name Python container methods; a Java method called
		// add or update is an ordinary call. Loaded rules still apply. What Joern applies to
		// Java is its default Java summaries (semantics.JoernJava), matched by full name,
		// after the loaded rules, unless the defaults are switched off.
		withDefaults := !options.NoDefaultSemantics
		options.NoDefaultSemantics = true
		report.DefaultSemanticsDigest = "none"
		if withDefaults {
			options.Semantics = semantics.Combine(options.Semantics, semantics.JoernJava())
			report.DefaultSemanticsDigest = semantics.JoernJava().Digest()
		}
	}
	if language == languageC {
		// The built-in mutator summaries name Python container methods; a C function
		// of the same name is an ordinary call. Loaded rules still apply. What Joern
		// applies to C is its default C library summaries (semantics.JoernC), after
		// the loaded rules, unless the defaults are switched off.
		withDefaults := !options.NoDefaultSemantics
		options.NoDefaultSemantics = true
		report.DefaultSemanticsDigest = "none"
		if withDefaults {
			options.Semantics = semantics.Combine(options.Semantics, semantics.JoernC())
			report.DefaultSemanticsDigest = semantics.JoernC().Digest()
		}
	}
	if options.MaxMethodBytes == 0 {
		options.MaxMethodBytes = 64 << 20
	}
	if options.MaxMethodBytes < 1<<10 || options.MaxMethodBytes > 1<<30 {
		return fail(fmt.Errorf("passes: method budget must be 1024..1073741824 bytes"))
	}
	if options.MaxEdges == 0 {
		options.MaxEdges = 20_000_000
	}
	if options.MaxCandidates == 0 {
		options.MaxCandidates = maxCandidates
	}
	if options.MaxCandidates < 1 || options.MaxCandidates > candidateLimit {
		return fail(fmt.Errorf("passes: candidate cap must be 1..%d", candidateLimit))
	}
	// Each stage that adds to the graph rebuilds it. A graph this run built is closed as soon as the
	// next stage has copied it, not at the end of the run, so that only one extra copy is ever alive;
	// the graph the caller passed in is never closed here.
	given := base
	defer func() {
		if base != given {
			base.Close() // the last rebuilt graph: overlay.Commit produces an independent result
		}
	}()
	retire := func(previous, next *graph.Graph) {
		if previous != given {
			previous.Close()
		}
		base = next
		metadata, _ = base.NodeRange(schema.MetaData) // Rebuild reassigns all NodeIDs
	}
	if language == languageJava {
		qualified, renamed, err := qualifyTypeNames(base)
		if err != nil {
			return fail(err)
		}
		if qualified != base {
			report.QualifiedTypeNames = uint32(renamed)
			retire(base, qualified)
		}
	}
	augmented, methodStubs, typeDeclStubs, err := addExternalStubs(base)
	if err != nil {
		return fail(err)
	}
	if augmented != base {
		report.ExternalMethodStubs = uint32(methodStubs)
		report.ExternalTypeDeclStubs = uint32(typeDeclStubs)
		retire(base, augmented)
	}
	augmented, typeNodes, err := addTypeStubs(base)
	if err != nil {
		return fail(err)
	}
	if augmented != base {
		report.TypeNodes = uint32(typeNodes)
		retire(base, augmented)
	}
	index, err := analysis.NewIndex(ctx, base)
	if err != nil {
		return fail(err)
	}
	overlay, err := graph.NewOverlay(base, schema.CFG, schema.Ref, schema.CallEdge, schema.CDG, schema.ReachingDef, schema.Dominate, schema.PostDominate, schema.InheritsFrom, schema.EvalType, schema.AliasOf)
	if err != nil {
		return fail(err)
	}
	defer overlay.Abort()
	runner := &runner{defaults: semantics.Defaults(), ctx: ctx, store: base, index: index, overlay: overlay, options: options, report: report, refs: make([]schema.NodeID, int(base.NodeCount())+1)}
	runner.language = language
	runner.report.Methods = len(index.Methods)
	runner.report.MaxCandidates = options.MaxCandidates
	unknownFirst, unknownEnd := base.NodeRange(schema.Unknown)
	for node := unknownFirst; node < unknownEnd; node++ {
		parser := base.String(node, schema.ParserTypeName)
		if parser == "ERROR" {
			runner.report.SyntaxErrors++
		}
		if parser != "import_statement" && parser != "import_from_statement" && parser != "future_import_statement" && parser != "ImportSpec" && !(language == languageJava && parser == "import_declaration") {
			runner.report.UnknownConstructs++
		}
	}
	runner.report.Limitations = []string{
		"Python analysis is flow-sensitive for local variables and context-sensitive for resolved calls; it is not a complete Python interpreter or type checker.",
		"Containers and tuples are conservative value unions. A plain field write (obj.f = value) flows to reads of the same field name in other methods through field-based, instance-insensitive heap edges that over-approximate (every instance of a class shares the field) and carry no call context; stores through receivers of unknown class, augmented and destructuring stores, setattr, __dict__, property setters, __slots__, reflection, generators, async scheduling, global/nonlocal writes and dynamic dispatch may be unresolved. A read of a property getter (exactly one decorator: @property, @cached_property or @functools.cached_property) receives the value the getter returns through a context-free edge, and a store through a property with a @name.setter flows into the setter's value parameter (the field-based edge that would bypass the setter is dropped for that class family); @name.deleter is ignored. Both use the same name-based family rule as an unknown-receiver field read. Other decorators, descriptors, a name defined twice, a store that could reach a plain read-only property and getattr are not linked.",
		"Receiver classes come from constructor calls, provable return classes, with-as __enter__ results, aliases and a bounded closed-world heap model; the typing is flow-insensitive per declaration, except that a use of a local variable defined only in its own method sees the definitions that reach it in the CFG (a definition inside a with, match or short-circuit operand never kills, and a use in a finally clause, a variable written by a nested function and a path that reaches the method entry keep the flow-insensitive answer); names declared global or nonlocal bind the enclosing variable. A receiver may be a set of up to 8 analyzed classes (the cap is Options.MaxCandidates, at most 64, recorded in the overlay metadata together with the number of unions it dropped) and a call then has one callee per class; a self call with more overriding methods than the cap stays unresolved; definitions in mutually exclusive arms of one if statement are excluded structurally, and any other unprovable definition leaves the call unresolved. The heap model types an instance field and a dict-container element as the union of every stored class, a user-defined mapping container only after its own code is checked to be a faithful mapping (collection base classes only, one container attribute created empty by __init__, __setitem__ storing its value parameter, __getitem__ returning what was read out of the container, nothing else storing into it or handing it to code that is not read-only), and a parameter as the union of the classes of every analyzed call site, solved as a least fixpoint when parameters depend on one another through call cycles (a cycle with no caller outside it stays unknown); a call that may reach the method without being resolved to it, or a splat that may supply the parameter, makes the parameter unknown. A field that starts as an empty list is typed by the union of the instance classes stored with append, insert or an index store, and its elements are read by iteration, indexing and pop, under the same never-aliased, never-escaped rule as a dict field (extend, augmented assignment, slice stores and any other use leave it unknown). Set and tuple contents, list-valued local variables and non-empty list literals, class-level attributes, async/generator returns, reflection and callers outside the analyzed sources are not resolved. Inherited methods are found through analyzed base classes in declaration order; a base that is not exactly one analyzed class stops the lookup unresolved when it could define the method. An unresolved call is not a safe verdict, and neither is a query with zero paths.",
		"Exception edges are conservative; finally cleanup on abrupt exits, context-manager effects and infeasible branch predicates are not fully modeled.",
		"Unresolved external calls propagate input values conservatively and are marked on returned paths; a summary is not a dependency-body trace. Following Joern, a call of a function or method defines its local-variable and parameter identifier arguments and its member-path arguments (self.items), and a store into a member path (data['k'] = v) defines that path: a use sees the definitions of the variable, of the same path, of a path that contains it and of a path inside it, unless it is only the base of a longer path, and binding the variable again drops its attribute paths but not its subscripts; aliases are not tracked. Operators follow Joern's default semantics: an index read takes the container only and a conditional its two branches. Built-in summaries of common container mutators (append, extend, insert, update, add, setdefault, __setitem__; matched by name for method calls that resolve to no analyzed code, the call stays unresolved, a loaded rule takes precedence) send their inputs to the receiver only. For any other unresolved call every argument also flows to those identifier arguments (a value passed in may have been stored into the receiver or another argument, unless --no-argument-assumption); a path that crosses such a hop reports it (argument_flows) because it is an assumption, and the search returns the path with the fewest such hops first. A resolved callee is summarized by its out-parameters instead: a store into the parameter or into a member of it reaches the argument at the call site, expanded only while no call context is open as in Joern, so a store made by a callee of the callee is not followed.",
	}
	if language == languageC {
		runner.report.Limitations = cLimitations
	}
	if language == languageGo {
		runner.report.Limitations = goLimitations
	}
	if language == languageJava {
		runner.report.Limitations = javaLimitations
	}
	if language == languageJS {
		runner.report.Limitations = jsLimitations
	}
	// The CFG comes first: the resolver reads it to find the definitions that reach a use.
	runner.buildCFG()
	if runner.err == nil && language == languageGo {
		runner.linkGo()
	} else if runner.err == nil && language == languageJava {
		runner.linkJava()
	} else if runner.err == nil && language == languageJS {
		runner.linkJS()
	} else if runner.err == nil && language == languageC {
		runner.linkC()
	} else if runner.err == nil {
		runner.link()
	}
	if runner.err == nil {
		runner.inheritance()
	}
	if runner.err == nil {
		runner.evalType()
	}
	if runner.err == nil {
		runner.aliasOf()
	}
	if runner.err == nil && options.Diagnose != nil && language == languagePython {
		runner.resolve.diagnoseParameters(options.Diagnose)
	}
	if runner.err == nil {
		runner.controlDependence()
	}
	if runner.err == nil {
		runner.dominance()
	}
	if runner.err == nil {
		runner.reachingDefinitions()
	}
	// Property edges first: heapEdges leaves out the field-based edges that a
	// setter replaces. Both model Python classes.
	if runner.err == nil && language == languagePython {
		runner.propertyEdges()
	}
	if runner.err == nil && language == languagePython {
		runner.heapEdges()
	}
	if runner.err == nil && (language == languageC || language == languageGo || language == languageJava || language == languageJS) {
		runner.globalEdges()
	}
	if runner.err == nil && runner.resolve != nil {
		runner.report.CandidateCapHits = runner.resolve.capHits
		runner.report.LargestDroppedUnion = runner.resolve.capLargest
		runner.report.SelfCallOverflows = runner.resolve.selfOverflows
	}
	if runner.err != nil {
		return nil, runner.report, runner.err
	}
	data, err := json.Marshal(Provenance{Format: "goern-overlays", Version: Version, Passes: []string{linkerPass(language), "cfg", "cdg", "dominators", "reaching-def", "inherits", "eval-type", "alias-of"}, Report: runner.report})
	if err != nil {
		return nil, runner.report, err
	}
	value, err := overlay.Intern(string(data))
	if err != nil {
		return nil, runner.report, err
	}
	if err := overlay.SetStringID(metadata, schema.Value, value); err != nil {
		return nil, runner.report, err
	}
	result, err := overlay.Commit(ctx)
	return result, runner.report, err
}

func ReadProvenance(store *graph.Graph) (Provenance, error) {
	var result Provenance
	first, end := store.NodeRange(schema.MetaData)
	if first == end {
		return result, fmt.Errorf("passes: no metadata")
	}
	value := store.String(first, schema.Value)
	if len(value) > 65536 {
		return result, fmt.Errorf("passes: overlay metadata exceeds limit")
	}
	if err := json.Unmarshal([]byte(value), &result); err != nil {
		return result, fmt.Errorf("passes: data-flow overlay is missing")
	}
	if result.Format != "goern-overlays" || result.Version != Version {
		return result, fmt.Errorf("passes: unsupported overlay version")
	}
	for _, required := range []string{"linker", "cfg", "cdg", "reaching-def"} {
		found := false
		for _, name := range result.Passes {
			if name == required || (required == "linker" && (name == linkerPass(languagePython) || name == linkerPass(languageC) || name == linkerPass(languageGo) || name == linkerPass(languageJava) || name == linkerPass(languageJS))) {
				found = true
				break
			}
		}
		if !found {
			return result, fmt.Errorf("passes: required overlay %s is missing", required)
		}
	}
	return result, nil
}

func (runner *runner) edge(kind schema.EdgeKind, source, target schema.NodeID, property schema.StringID) {
	if runner.err != nil || source == 0 || target == 0 {
		return
	}
	if runner.added >= runner.options.MaxEdges {
		runner.err = fmt.Errorf("passes: derived edge budget exceeded (%d)", runner.options.MaxEdges)
		return
	}
	runner.added++
	if runner.added&4095 == 0 {
		runner.err = runner.ctx.Err()
		if runner.err != nil {
			return
		}
	}
	runner.err = runner.overlay.AddEdge(kind, source, target, property)
	switch kind {
	case schema.CFG:
		runner.report.CFGEdges++
	case schema.Ref:
		runner.report.REFEdges++
	case schema.CallEdge:
		runner.report.CallEdges++
	case schema.CDG:
		runner.report.CDGEdges++
	case schema.ReachingDef:
		runner.report.ReachingDefEdges++
	case schema.Dominate:
		runner.report.DominateEdges++
	case schema.PostDominate:
		runner.report.PostDominateEdges++
	case schema.InheritsFrom:
		runner.report.InheritsFromEdges++
	case schema.EvalType:
		runner.report.EvalTypeEdges++
	case schema.AliasOf:
		runner.report.AliasOfEdges++
	}
}
func (runner *runner) name(node schema.NodeID) string          { return runner.store.String(node, schema.Name) }
func (runner *runner) kind(node schema.NodeID) schema.NodeKind { return runner.store.NodeKind(node) }

const (
	languagePython = "PYTHONSRC"
	languageC      = "NEWC"
)

func linkerPass(language string) string {
	switch language {
	case languageC:
		return "c-linker"
	case languageGo:
		return "go-linker"
	case languageJava:
		return "java-linker"
	case languageJS:
		return "js-linker"
	}
	return "python-linker"
}

var cLimitations = []string{
	"C and C++ analysis is flow-sensitive for local variables and context-sensitive for calls the linker resolves; there is no type checker. The preprocessor expands macros and evaluates conditional compilation (inactive branches are kept unless defines or a compilation database are given); an include that is not found, or code that still does not parse, is reported and becomes an unknown construct. Aliases follow Joern's pointer-alias map within a function, not across calls.",
	"Following Joern, a variable is defined by assignment and by being an argument of a call, and an access path (p->f, v.f, a[i], *p) is defined by a store into it: a use sees the definitions of the variable, of the same path, of a path that contains it and of a path inside it, unless it is only the base of a longer path. Passing &x defines x. Operators follow Joern's default semantics, and calls to the C library functions in Joern's default semantics (strlen, atoi, free, strncpy, ...) use its summaries; --no-default-semantics removes them.",
	"Calls resolve to functions of the analyzed sources by name, narrowed for C++ by argument count, receiver and class hierarchy; a name shared by more than --max-candidates methods stays unresolved. Calls through function pointers, struct fields and lambdas are resolved by following the function values that reach them, within a work bound. An unresolved call (libc without a summary, a function from a header that is not analyzed) is not a safe verdict: every argument is assumed to flow to its identifier and address-of arguments and to its result, and a path through such an assumption reports it. File-scope variables and the data members of a class are shared by the functions that use them through context-free heap edges. A query with zero paths is not a safe verdict.",
	"C++ has no template instantiation, overload resolution by type, operator-overload resolution, implicit constructor or destructor calls, or exception flow out of callees; setjmp/longjmp, signal handlers, inline assembly and computed goto are not modeled.",
}
