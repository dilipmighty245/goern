package passes

import (
	"strings"

	"goern/cpg/schema"
)

// Access edges tell a taint search which member of a variable a REACHING_DEF edge is about.
//
// A call defines the arguments that its callee may write, and the pass cannot know which
// member of an argument the callee stored into: the definition covers the whole variable. A
// later read of one member, b.w, sees it, as a read of b.w must see a store that replaced
// all of b. A search that crosses that edge and follows the argument into the callee's
// out-parameter has to remember what the read wanted: the callee that stored this.v did not
// write this.w, and a flow found through its store of v is not a flow into b.w.
//
// The property of such an edge is its label, then accessSeparator, then the kind of access
// and the path:
//
//	into a read:   the definition is a call's, the path is what the read asks of it
//	               (the read's path below the definition's): "b@call:.w"
//	into an out-parameter: the definition wrote the path ("this@path:.v"), or is a call's
//	               that passed it on ("this@call:.v"); "this@call:" passed the whole variable
//
// Only Java emits them; every other edge has the plain label, which a search follows
// without a restriction.
const (
	accessSeparator = "@"
	accessCall      = "call:"
	accessWritten   = "path:"
)

// accessProperty is the property of an access edge.
func accessProperty(label string, call bool, path string) string {
	kind := accessWritten
	if call {
		kind = accessCall
	}
	return label + accessSeparator + kind + path
}

// ParseAccessEdge reads the property of a REACHING_DEF edge. It reports whether the edge is an
// access edge, whether its definition is a call's, and the access path.
func ParseAccessEdge(property string) (call bool, path string, ok bool) {
	_, rest, found := strings.Cut(property, accessSeparator)
	if !found {
		return false, "", false
	}
	if path, ok = strings.CutPrefix(rest, accessCall); ok {
		return true, path, true
	}
	path, ok = strings.CutPrefix(rest, accessWritten)
	return false, path, ok
}

// AccessRelated reports whether a store of the path written can be what a use of the path
// demanded sees: the paths are the same, one contains the other, or either is the whole
// variable. An empty path is the variable itself.
func AccessRelated(written, demanded string) bool {
	return relatedAccess(written, demanded, false)
}

// RelativeAccess returns the path of use below the path of definition: what remains of use
// when the elements of definition are taken off its front. It is empty when use ends at or
// above definition.
func RelativeAccess(definition, use string) string {
	for definition != "" && use != "" {
		_, restDefinition := nextElement(definition)
		_, restUse := nextElement(use)
		definition, use = restDefinition, restUse
	}
	if definition != "" {
		return ""
	}
	return use
}

// accessExtent is the path that a read of a path base goes on to read: for the b of b.w.x the
// ".w.x" of the whole chain, since the read of b alone is only the way to the member.
func (runner *runner) accessExtent(node schema.NodeID, code string) string {
	for runner.isPathBase(node) {
		parent := runner.index.Parent[node]
		_, text, ok := runner.memberPath(parent)
		if !ok {
			break
		}
		node, code = parent, text
	}
	return code
}

// accessLabel is the property of the edge from a definition to a use of the same variable: the
// plain label, or the label of an access edge where the search has to know which member the
// edge is about.
func (runner *runner) accessLabel(label schema.StringID, def definition, extent string, outParameter bool) schema.StringID {
	var call bool
	var path string
	switch {
	case outParameter:
		if !def.call && def.code == "" {
			return label
		}
		call, path = def.call, def.code
	case def.call:
		if path = RelativeAccess(def.code, extent); path == "" {
			return label
		}
		call = true
	default:
		return label
	}
	property, err := runner.overlay.Intern(accessProperty(runner.store.InternedString(label), call, path))
	if err != nil {
		runner.err = err
		return label
	}
	return property
}
