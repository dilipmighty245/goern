package passes

import (
	"path"
	"strings"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

// qualifyTypeNames gives the type of a node the full name of the class it names when the Java
// frontend could only write the simple name. The frontend lowers one file at a time, so a reference
// to a class of the same package in another file stays bare (Widget); here every file is known. A bare
// name is qualified only when exactly one top-level class of that name is declared in the same
// directory as the file the node is in, taken as its package; a name that matches nothing, or that
// matches no class of the directory, is left as it is, as is a name that a member or local class of
// the file, or a member class inherited by a class that extends something, may stand for. An array
// type keeps its brackets.
//
// It returns base unchanged, with count 0, when there is nothing to qualify, so that a graph that is
// already complete is not rebuilt. Otherwise it returns a fresh graph from graph.Rebuild.
func qualifyTypeNames(base *graph.Graph) (*graph.Graph, int, error) {
	type location struct{ directory, simple string }
	type fileName struct{ filename, simple string }
	declared := make(map[location]string)
	ambiguous := make(map[location]bool)
	// shadowed: a file declares a member or local class of that simple name, which beats a class of
	// the package. nested: some class of the project declares a member class of that name, which a
	// class that extends it inherits.
	shadowed := make(map[fileName]bool)
	nested := make(map[string]bool)
	first, end := base.NodeRange(schema.TypeDecl)
	for id := first; id < end; id++ {
		if base.Byte(id, schema.IsExternal) != 0 {
			continue
		}
		full := base.String(id, schema.FullName)
		if full == "" {
			continue
		}
		if strings.ContainsAny(full, "$<>") {
			simple := full[strings.LastIndexAny(full, "$.")+1:]
			shadowed[fileName{base.String(id, schema.Filename), simple}] = true
			nested[simple] = true
			continue
		}
		spot := location{path.Dir(base.String(id, schema.Filename)), full[strings.LastIndexByte(full, '.')+1:]}
		if existing, seen := declared[spot]; seen && existing != full {
			ambiguous[spot] = true
			continue
		}
		declared[spot] = full
	}
	if len(declared) == 0 {
		return base, 0, nil
	}
	// extending maps a file to whether one of its classes extends or implements anything but the
	// implicit bases: such a class may inherit a member class that hides a class of the package.
	extending := make(map[string]bool)
	first, end = base.NodeRange(schema.TypeRef)
	for id := first; id < end; id++ {
		if base.String(id, schema.ParserTypeName) != "inherits_from" {
			continue
		}
		switch base.String(id, schema.TypeFullName) {
		case "java.lang.Object", "java.lang.Enum", "java.lang.Record":
		default:
			extending[base.String(id, schema.Filename)] = true
		}
	}

	kinds := []schema.NodeKind{
		schema.Identifier, schema.Local, schema.Member, schema.MethodReturn, schema.Call,
		schema.Literal, schema.MethodParameterIn, schema.MethodParameterOut, schema.TypeRef,
	}
	type rename struct {
		node schema.NodeID
		name string
	}
	var renames []rename
	for _, kind := range kinds {
		first, end := base.NodeRange(kind)
		for id := first; id < end; id++ {
			typeName := base.String(id, schema.TypeFullName)
			simple := strings.TrimRight(typeName, "[]")
			if simple == "" || simple[0] < 'A' || simple[0] > 'Z' || strings.ContainsAny(simple, ".$<>(") || simple == "ANY" {
				continue
			}
			filename := base.String(id, schema.Filename)
			spot := location{path.Dir(filename), simple}
			full, ok := declared[spot]
			if !ok || ambiguous[spot] || full == simple || shadowed[fileName{filename, simple}] || (extending[filename] && nested[simple]) {
				continue
			}
			renames = append(renames, rename{id, full + typeName[len(simple):]})
		}
	}
	if len(renames) == 0 {
		return base, 0, nil
	}

	rebuilder, err := graph.Rebuild(base, graph.Options{})
	if err != nil {
		return nil, 0, err
	}
	builder := rebuilder.Builder()
	for _, change := range renames {
		if err := builder.SetString(rebuilder.Old(change.node), schema.TypeFullName, change.name); err != nil {
			return nil, 0, err
		}
	}
	qualified, _, err := builder.Freeze()
	if err != nil {
		return nil, 0, err
	}
	return qualified, len(renames), nil
}
