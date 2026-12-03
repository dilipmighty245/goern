package passes

import (
	"sort"

	"goern/cpg/schema"
)

// classSet is the set of classes an expression may evaluate to. A nil set means
// that nothing is proven, so any member that cannot be typed makes the whole
// union unknown. Members are sorted and unique.
//
// A member with the classObject bit stands for the class itself, as a value,
// rather than for an instance of the class: "HANDLERS = {'a': A}" holds class
// objects, and calling one constructs an instance. The bit keeps the two apart,
// so a class object is never mistaken for a receiver.
type classSet []schema.NodeID

const classObject schema.NodeID = 1 << 31

// maxCandidates is the default cap on how many classes one expression may stand
// for. A larger union is treated as unknown, which keeps every call's edge count
// at most the cap and the result independent of how large an over-approximation
// could grow. Options.MaxCandidates changes it, up to candidateLimit.
const maxCandidates = 8

// candidateLimit is the largest cap that Options.MaxCandidates accepts.
const candidateLimit = 64

func singleton(class schema.NodeID) classSet {
	if class == 0 {
		return nil
	}
	return classSet{class}
}

// unionSets merges sets. The result is nil when any input is unknown, when there
// is no input, or when the union exceeds maxCandidates.
func unionSets(sets ...classSet) classSet {
	merged, _ := mergeSets(sets, maxCandidates)
	return merged
}

// mergeSets is unionSets with a given cap that also reports how many distinct
// classes a union that exceeded it had, and zero otherwise.
func mergeSets(sets []classSet, limit int) (classSet, int) {
	var merged classSet
	for _, set := range sets {
		if len(set) == 0 {
			return nil, 0
		}
		merged = append(merged, set...)
	}
	if len(merged) == 0 {
		return nil, 0
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i] < merged[j] })
	unique := merged[:1]
	for _, class := range merged[1:] {
		if class != unique[len(unique)-1] {
			unique = append(unique, class)
		}
	}
	if len(unique) > limit {
		return nil, len(unique)
	}
	return unique, 0
}

// union is unionSets that counts the unions dropped for exceeding maxCandidates
// (see Report.CandidateCapHits), so the effect of the cap can be measured.
func (res *resolver) union(sets ...classSet) classSet {
	merged, size := mergeSets(sets, res.limit)
	if size > 0 {
		res.capHits++
		res.capLargest = max(res.capLargest, size)
	}
	return merged
}

// same reports whether two sets have the same members.
func (set classSet) same(other classSet) bool {
	if len(set) != len(other) {
		return false
	}
	for i, class := range set {
		if class != other[i] {
			return false
		}
	}
	return true
}

// instances reports whether every member is an instance class.
func (set classSet) instances() bool {
	for _, class := range set {
		if class&classObject != 0 {
			return false
		}
	}
	return len(set) > 0
}

// objects reports whether every member is a class object.
func (set classSet) objects() bool {
	for _, class := range set {
		if class&classObject == 0 {
			return false
		}
	}
	return len(set) > 0
}

// classes drops the class-object bit.
func (set classSet) classes() []schema.NodeID {
	result := make([]schema.NodeID, len(set))
	for i, class := range set {
		result[i] = class &^ classObject
	}
	return result
}

// single is the one instance class of the set, or zero.
func (set classSet) single() schema.NodeID {
	if len(set) == 1 && set[0]&classObject == 0 {
		return set[0]
	}
	return 0
}

func sortedUnique(nodes []schema.NodeID) []schema.NodeID {
	sort.Slice(nodes, func(i, j int) bool { return nodes[i] < nodes[j] })
	unique := nodes[:0]
	for _, node := range nodes {
		if node != 0 && (len(unique) == 0 || unique[len(unique)-1] != node) {
			unique = append(unique, node)
		}
	}
	return unique
}
