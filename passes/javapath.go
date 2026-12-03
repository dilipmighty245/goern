package passes

import (
	"strconv"
	"strings"

	"goern/cpg/schema"
)

// javaMemberPath recognizes a Java access path: fields and array elements, a.f and a[i],
// rooted at a local variable or parameter (this included), or at a field that nothing else
// declares: the static field of a class written Class.f. The key is the elements after the
// root, as for C (caccess.go).
func (runner *runner) javaMemberPath(node schema.NodeID) (schema.NodeID, string, bool) {
	if root, key, ok := runner.accessKey(node); ok {
		switch runner.kind(root) {
		case schema.Local, schema.MethodParameterIn, schema.Member:
			return root, key, true
		}
		return 0, "", false
	}
	return runner.javaStaticPath(node)
}

// javaStaticPath finds the path that starts at a static field: Class.f, Class.f.g, Class.f[0].
// The class is an identifier no declaration binds, typed as an analyzed class; the root is the
// field, so every access of the field in a method is one variable.
func (runner *runner) javaStaticPath(node schema.NodeID) (schema.NodeID, string, bool) {
	if runner.cpp == nil {
		return 0, "", false
	}
	index := runner.index
	var chain []schema.NodeID
	current := node
	for depth := 0; depth < 16 && runner.kind(current) == schema.Call; depth++ {
		name := runner.name(current)
		if name != "<operator>.fieldAccess" && name != "<operator>.indexAccess" {
			break
		}
		chain = append(chain, current)
		current = index.Argument(current, 1)
	}
	if len(chain) == 0 || current == 0 || runner.kind(current) != schema.Identifier || runner.refs[current] != 0 {
		return 0, "", false
	}
	innermost := chain[len(chain)-1]
	if runner.name(innermost) != "<operator>.fieldAccess" {
		return 0, "", false
	}
	field := index.Argument(innermost, 2)
	if field == 0 || runner.kind(field) != schema.FieldIdentifier {
		return 0, "", false
	}
	root := schema.NodeID(0)
	for _, class := range runner.java.receiverClasses(current) {
		if root = runner.cpp.member(class, runner.name(field), 0); root != 0 {
			break
		}
	}
	if root == 0 {
		return 0, "", false
	}
	var key strings.Builder
	for i := len(chain) - 2; i >= 0; i-- {
		if runner.name(chain[i]) == "<operator>.fieldAccess" {
			member := index.Argument(chain[i], 2)
			if member == 0 {
				return 0, "", false
			}
			key.WriteString("." + runner.name(member))
			continue
		}
		if position, constant := runner.constantIndex(index.Argument(chain[i], 2)); constant {
			key.WriteString("[" + strconv.FormatInt(position, 10) + "]")
		} else {
			key.WriteString("[?]")
		}
	}
	return root, key.String(), true
}
