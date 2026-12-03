package passes

import (
	"sort"

	"goern/cpg/schema"
)

// maxHeapPairs bounds the store/read pairs that one field name may link. A
// field name with more pairs (a very common attribute name, for example) is
// skipped whole and counted in Report.HeapFieldsSkipped, so a missing heap edge
// is never silent and the result does not depend on iteration order.
const maxHeapPairs = 1 << 14

// heapEdges links the value of a plain field write to every read of the same
// field name that may see it, across methods. Local reaching definitions stop
// at a method boundary and a call with a resolved target adds no argument
// edges, so without these edges a value stored by one method (typically
// self.f = parameter) never reaches a later read obj.f.
//
// The model is field-based and instance-insensitive, and it over-approximates:
//
//   - A store whose receiver class is provable links to a read whose receiver
//     class is provable when the two classes are equal or one derives from the
//     other (by the same analyzed-base rule the heap model uses).
//   - A read whose receiver class is unknown links to the stores of a field only
//     when every provable store receiver of that name belongs to one family of
//     related classes. Such a read may in fact be on an object of a class that
//     is not analyzed, so the edge is a guess from the field name alone.
//   - A store whose receiver class is unknown links to nothing, and neither do
//     augmented, destructuring and with-as stores, setattr, __dict__ writes,
//     properties, __slots__ and class-level attributes.
//   - Which instance holds the value is ignored: every instance of a class
//     shares the field.
//
// The edge property is HeapEdgePrefix followed by the field name, which is how
// a traversal tells these edges from local definitions.
func (runner *runner) heapEdges() {
	res := runner.resolve
	names := make([]string, 0, len(res.storeSites))
	for name := range res.storeSites {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := runner.ctx.Err(); err != nil {
			runner.err = err
			return
		}
		reads := res.fieldReads(name)
		stores := res.storeSites[name]
		if len(reads) == 0 {
			continue
		}
		if len(reads)*len(stores) > maxHeapPairs {
			runner.report.HeapFieldsSkipped++
			continue
		}
		classes := make([]schema.NodeID, len(stores))
		owners := make([]schema.NodeID, 0, len(stores))
		for i, assignment := range stores {
			left := runner.index.Argument(assignment, 1)
			classes[i] = res.typeOf(runner.index.Argument(left, 1))
			if classes[i] != 0 {
				owners = append(owners, classes[i])
			}
		}
		family := res.oneFamily(owners)
		property, err := runner.overlay.Intern(HeapEdgePrefix + name)
		if err != nil {
			runner.err = err
			return
		}
		linked := false
		for _, read := range reads {
			readClass := res.typeOf(runner.index.Argument(read, 1))
			for i, assignment := range stores {
				class := classes[i]
				if class == 0 || (readClass == 0 && !family) || (readClass != 0 && !res.related(class, readClass)) {
					continue
				}
				if res.throughSetter(name, class, readClass) || runner.samePathInOneMethod(assignment, read) {
					continue
				}
				runner.edge(schema.ReachingDef, runner.index.Argument(assignment, 2), read, property)
				linked = true
			}
		}
		if linked {
			runner.report.HeapFieldsLinked++
		}
		if runner.err != nil {
			return
		}
	}
}

// fieldReads are the accesses of a field name that are not the target of a
// plain assignment, in node order.
func (res *resolver) fieldReads(name string) []schema.NodeID {
	var reads []schema.NodeID
	for _, access := range res.accesses[name] {
		parent := res.runner.index.Parent[access]
		if res.runner.kind(parent) == schema.Call && res.runner.name(parent) == "<operator>.assignment" &&
			res.runner.index.Argument(parent, 1) == access {
			continue
		}
		reads = append(reads, access)
	}
	return reads
}

// oneFamily reports whether the classes are pairwise related, so that they can
// stand for one instance hierarchy. An empty set is not a family.
func (res *resolver) oneFamily(classes []schema.NodeID) bool {
	if len(classes) == 0 {
		return false
	}
	for i, left := range classes {
		for _, right := range classes[i+1:] {
			if !res.related(left, right) {
				return false
			}
		}
	}
	return true
}

// throughSetter reports whether a store and a read of a name go through a
// property setter and getter, so that the value reaches the read by way of the
// setter's body (propertyEdges) and the field-based edge would only bypass it:
// the store or the read is on a class related to one that defines a setter.
func (res *resolver) throughSetter(name string, storeClass, readClass schema.NodeID) bool {
	for _, setter := range res.setterClasses[name] {
		if res.related(storeClass, setter) || (readClass != 0 && res.related(readClass, setter)) {
			return true
		}
	}
	return false
}
