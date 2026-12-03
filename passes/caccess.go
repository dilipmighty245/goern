package passes

import (
	"strconv"
	"strings"

	"goern/cpg/schema"
)

// This file follows Joern's access-path algebra (semanticcpg accesspath) for C.
// An access path is a root variable and a sequence of elements:
//
//	"*"    dereference            p->f is *.f, and p[0] is *
//	".f"   field f
//	"[n]"  constant index n       a[1]
//	"[?]"  variable index         matches any index
//	"&"    address-of             & and * cancel: (&v)->f is .f
//
// A key is the elements written one after another ("*.f", "[1].g"), so a key is a
// prefix of another exactly when its elements are.

// accessKey returns the root declaration and key of an access path rooted at a
// variable, or false when the node is not one.
func (runner *runner) accessKey(node schema.NodeID) (schema.NodeID, string, bool) {
	var elements []string
	root, ok := runner.accessElements(node, &elements, 0)
	if !ok {
		return 0, "", false
	}
	return root, strings.Join(elements, ""), true
}

func (runner *runner) accessElements(node schema.NodeID, elements *[]string, depth int) (schema.NodeID, bool) {
	if node == 0 || depth > 16 {
		return 0, false
	}
	index := runner.index
	push := func(element string) {
		last := len(*elements) - 1
		switch {
		case element == "*" && last >= 0 && (*elements)[last] == "&", element == "&" && last >= 0 && (*elements)[last] == "*":
			*elements = (*elements)[:last]
		default:
			*elements = append(*elements, element)
		}
	}
	switch runner.kind(node) {
	case schema.Identifier:
		root := runner.refs[node]
		return root, root != 0
	case schema.Call:
		name := runner.name(node)
		base := index.Argument(node, 1)
		switch name {
		case "<operator>.fieldAccess", "<operator>.indirectFieldAccess":
			root, ok := runner.accessElements(base, elements, depth+1)
			member := index.Argument(node, 2)
			if !ok || member == 0 {
				return 0, false
			}
			if name == "<operator>.indirectFieldAccess" {
				push("*")
			}
			push("." + runner.name(member))
			return root, true
		case "<operator>.indirection":
			root, ok := runner.accessElements(base, elements, depth+1)
			if ok {
				push("*")
			}
			return root, ok
		case "<operator>.addressOf":
			root, ok := runner.accessElements(base, elements, depth+1)
			if ok {
				push("&")
			}
			return root, ok
		case "<operator>.indirectIndexAccess", "<operator>.indexAccess":
			root, ok := runner.accessElements(base, elements, depth+1)
			if !ok {
				return 0, false
			}
			position, constant := runner.constantIndex(index.Argument(node, 2))
			switch {
			case constant && position == 0 && name == "<operator>.indirectIndexAccess":
				push("*")
			case constant:
				push("[" + strconv.FormatInt(position, 10) + "]")
			default:
				push("[?]")
			}
			return root, true
		}
	}
	return 0, false
}

// constantIndex reads an integer literal index.
func (runner *runner) constantIndex(node schema.NodeID) (int64, bool) {
	if node == 0 || runner.kind(node) != schema.Literal {
		return 0, false
	}
	value, err := strconv.ParseInt(strings.TrimRight(runner.store.String(node, schema.Code), "uUlL"), 0, 64)
	return value, err == nil
}

// nextElement splits the first element off a key.
func nextElement(key string) (element, rest string) {
	if key == "" {
		return "", ""
	}
	end := 1
	if key[0] == '[' {
		end = strings.IndexByte(key, ']') + 1
		if end == 0 {
			end = len(key)
		}
	} else {
		for end < len(key) && !strings.ContainsRune("*.[&", rune(key[end])) {
			end++
		}
	}
	return key[:end], key[end:]
}

func sameElement(a, b string) bool {
	return a == b || a == "[?]" && b[0] == '[' || b == "[?]" && a[0] == '['
}

// compareKeys relates two keys: whether the first is a prefix of the second
// (possibly equal) and whether the second is a prefix of the first. A variable
// index matches any index.
func compareKeys(a, b string) (aPrefix, bPrefix bool) {
	for a != "" && b != "" {
		x, restA := nextElement(a)
		y, restB := nextElement(b)
		if !sameElement(x, y) {
			return false, false
		}
		a, b = restA, restB
	}
	return a == "", b == ""
}

// relatedAccess is relatedPaths for access-path keys: a definition of written is
// seen by a use of read when the variable itself is defined, the paths are the
// same, the definition's path contains the use, or the use contains the definition's
// path and is not merely the base of a longer path.
func relatedAccess(written, read string, base bool) bool {
	if written == "" || read == "" {
		return written == "" || !base
	}
	writtenPrefix, readPrefix := compareKeys(written, read)
	return writtenPrefix || (readPrefix && !base)
}

// aliasedAccess reports whether a definition of the path written, rooted at a
// pointer, is seen by a use of read, rooted at the variable that the pointer
// points to, or the other way round (Joern's isFieldAliasAcrossPointer). The
// path through the pointer must start with a dereference, which is taken off.
func aliasedAccess(pointerPath, structPath string, writtenThroughPointer bool, base bool) bool {
	if !strings.HasPrefix(pointerPath, "*") {
		return false
	}
	rest := pointerPath[1:]
	if writtenThroughPointer {
		return relatedAccess(rest, structPath, base)
	}
	return relatedAccess(structPath, rest, base)
}

// pointerAliases are the intraprocedural pointers of a method that point to one
// variable (Joern's PointerAliasMap): a local or parameter that is assigned only
// the address of one variable, "p = &s", "p = &s.f" or "p = (T *)&s", maps to that
// variable. Flow-insensitive, no pointer arithmetic.
func (runner *runner) pointerAliases(method schema.NodeID) map[schema.NodeID]schema.NodeID {
	const notAnAddress = schema.NodeID(^uint32(0))
	var targets map[schema.NodeID]map[schema.NodeID]bool
	for _, node := range runner.index.Members(method) {
		if runner.kind(node) != schema.Call || runner.name(node) != "<operator>.assignment" {
			continue
		}
		target := runner.index.Argument(node, 1)
		if runner.kind(target) != schema.Identifier || runner.refs[target] == 0 {
			continue
		}
		pointer := runner.refs[target]
		if k := runner.kind(pointer); k != schema.Local && k != schema.MethodParameterIn {
			continue
		}
		pointee := runner.addressTarget(runner.index.Argument(node, 2))
		if pointee == 0 {
			pointee = notAnAddress
		}
		if targets == nil {
			targets = make(map[schema.NodeID]map[schema.NodeID]bool)
		}
		if targets[pointer] == nil {
			targets[pointer] = make(map[schema.NodeID]bool)
		}
		targets[pointer][pointee] = true
	}
	var aliases map[schema.NodeID]schema.NodeID
	for pointer, pointees := range targets {
		if len(pointees) != 1 || pointees[notAnAddress] {
			continue
		}
		for pointee := range pointees {
			if aliases == nil {
				aliases = make(map[schema.NodeID]schema.NodeID)
			}
			aliases[pointer] = pointee
		}
	}
	return aliases
}

// addressTarget is the variable whose address an expression takes: &s, &s.f, or
// either under a cast. It is zero for anything else.
func (runner *runner) addressTarget(expression schema.NodeID) schema.NodeID {
	if expression == 0 || runner.kind(expression) != schema.Call {
		return 0
	}
	switch runner.name(expression) {
	case "<operator>.cast":
		return runner.addressTarget(runner.index.Argument(expression, 2))
	case "<operator>.addressOf":
		operand := runner.index.Argument(expression, 1)
		switch {
		case runner.kind(operand) == schema.Identifier:
			return runner.declarationOf(operand)
		case runner.kind(operand) == schema.Call && runner.name(operand) == "<operator>.fieldAccess":
			root, _, ok := runner.accessKey(operand)
			if ok {
				return root
			}
		}
	}
	return 0
}

// declarationOf is the local or parameter an identifier refers to.
func (runner *runner) declarationOf(identifier schema.NodeID) schema.NodeID {
	declaration := runner.refs[identifier]
	if k := runner.kind(declaration); k == schema.Local || k == schema.MethodParameterIn {
		return declaration
	}
	return 0
}
