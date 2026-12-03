package passes

import (
	"sort"

	"goern/cpg/schema"
)

// Reasons why the classes of a parameter are unknown (see callerTypes).
const (
	BlockVariadic       = "variadic"            // *args or **kwargs parameter
	BlockEscapes        = "escapes-as-value"    // the method is used as a value, so callers are unknowable
	BlockDescendants    = "has-descendants"     // __init__ of a class that has subclasses
	BlockDecorated      = "decorated"           // a decorator other than staticmethod/classmethod
	BlockUnresolvedCall = "unresolved-call"     // a same-named call that is not resolved to a target
	BlockInitializer    = "initializer-may-run" // a constructor call whose callee list was withheld
	BlockUnbound        = "unbound-argument"    // a resolved call that does not certainly bind the parameter
	BlockArgument       = "unknown-argument"    // a resolved call whose argument has no known class
)

// blocker is why callerTypes returned unknown: the reason, and the call and
// argument (or decorator) that caused it where there is one.
type blocker struct {
	reason         string
	call, argument schema.NodeID
}

// Site is a source position.
type Site struct {
	File string `json:"file"`
	Line uint32 `json:"line"`
	Code string `json:"code"`
}

// ParameterDiagnosis explains one parameter whose classes are unknown. When the
// blocking argument is itself an unknown parameter, Cause explains that one, so
// the chain ends at the first reason that does not depend on another parameter.
type ParameterDiagnosis struct {
	Method    string              `json:"method"`
	Parameter string              `json:"parameter"`
	Reason    string              `json:"reason"`
	Call      *Site               `json:"call,omitempty"`
	Argument  *Site               `json:"argument,omitempty"`
	Cause     *ParameterDiagnosis `json:"cause,omitempty"`
}

func (res *resolver) site(node schema.NodeID) *Site {
	if node == 0 {
		return nil
	}
	store := res.runner.store
	return &Site{File: store.String(node, schema.Filename), Line: store.Uint(node, schema.LineNumber), Code: store.String(node, schema.Code)}
}

// diagnose explains why a parameter is unknown, or returns nil when it is typed.
func (res *resolver) diagnose(parameter schema.NodeID, seen map[schema.NodeID]bool) *ParameterDiagnosis {
	runner := res.runner
	if seen[parameter] || len(seen) > 16 {
		return nil
	}
	seen[parameter] = true
	if res.parameterTypes(parameter) != nil {
		return nil
	}
	why, ok := res.reasons[parameter]
	if !ok {
		why = blocker{reason: "cycle-without-outside-caller"}
	}
	result := &ParameterDiagnosis{
		Method: runner.store.String(runner.index.Owner[parameter], schema.FullName), Parameter: runner.name(parameter),
		Reason: why.reason, Call: res.site(why.call), Argument: res.site(why.argument),
	}
	if why.reason == BlockArgument && runner.kind(why.argument) == schema.Identifier {
		if declaration := runner.refs[why.argument]; declaration != 0 && runner.kind(declaration) == schema.MethodParameterIn {
			result.Cause = res.diagnose(declaration, seen)
		}
	}
	return result
}

// diagnoseParameters reports every positional parameter whose classes are
// unknown, in node order. Run only when Options.Diagnose is set.
func (res *resolver) diagnoseParameters(report func(ParameterDiagnosis)) {
	runner := res.runner
	res.reasons = make(map[schema.NodeID]blocker)
	first, end := runner.store.NodeRange(schema.MethodParameterIn)
	var parameters []schema.NodeID
	for node := first; node < end; node++ {
		if len(res.definitions[node]) == 0 && runner.index.Owner[node] != 0 {
			parameters = append(parameters, node)
		}
	}
	sort.Slice(parameters, func(i, j int) bool { return parameters[i] < parameters[j] })
	for _, parameter := range parameters {
		if runner.store.Int(parameter, schema.Index) == 0 && runner.kind(runner.index.Parent[runner.index.Owner[parameter]]) == schema.TypeDecl {
			continue
		}
		if diagnosis := res.diagnose(parameter, make(map[schema.NodeID]bool)); diagnosis != nil {
			report(*diagnosis)
		}
	}
	res.reasons = nil
}
