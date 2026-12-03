// Package analysis provides flat, snapshot-scoped indexes shared by passes and
// taint queries. It never retains a graph beyond the caller's ownership period.
package analysis

import (
	"context"
	"fmt"
	"sort"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

type Index struct {
	Graph                        *graph.Graph
	Owner, Parent, Lexical, Exit []schema.NodeID
	Methods                      []schema.NodeID
	ast, members                 Relation
}

func NewIndex(ctx context.Context, store *graph.Graph) (*Index, error) {
	count := int(store.NodeCount()) + 1
	index := &Index{Graph: store, Owner: make([]schema.NodeID, count), Parent: make([]schema.NodeID, count),
		Lexical: make([]schema.NodeID, count), Exit: make([]schema.NodeID, count)}
	var astPairs, memberPairs []uint64
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		if uint32(node)&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if store.NodeKind(node) == schema.Method && store.Byte(node, schema.IsExternal) == 0 {
			index.Methods = append(index.Methods, node)
		}
		cursor := store.Out(node, schema.AST)
		for cursor.Next() {
			child := cursor.Node()
			if index.Parent[child] != 0 && index.Parent[child] != node {
				return nil, fmt.Errorf("analysis: AST has multiple parents at node %d", child)
			}
			index.Parent[child] = node
			astPairs = append(astPairs, Pair(node, child))
		}
	}
	for _, method := range index.Methods {
		index.Owner[method] = method
		cursor := store.Out(method, schema.Contains)
		for cursor.Next() {
			node := cursor.Node()
			if store.NodeKind(node) == schema.Method {
				continue
			}
			if index.Owner[node] != 0 && index.Owner[node] != method {
				return nil, fmt.Errorf("analysis: ambiguous ownership at node %d", node)
			}
			index.Owner[node] = method
			memberPairs = append(memberPairs, Pair(method, node))
			if store.NodeKind(node) == schema.MethodReturn {
				index.Exit[method] = node
			}
		}
		for parent, steps := index.Parent[method], 0; parent != 0; parent = index.Parent[parent] {
			steps++
			if steps > count {
				return nil, fmt.Errorf("analysis: cyclic AST")
			}
			if store.NodeKind(parent) == schema.Method {
				index.Lexical[method] = parent
				break
			}
		}
	}
	index.ast = BuildRelation(store.NodeCount(), astPairs)
	index.members = BuildRelation(store.NodeCount(), memberPairs)
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		children := index.ast.Out(node)
		sort.Slice(children, func(i, j int) bool {
			left, right := children[i], children[j]
			lo, ro := store.Uint(left, schema.Order), store.Uint(right, schema.Order)
			if lo != ro {
				return lo < ro
			}
			return left < right
		})
	}
	return index, ctx.Err()
}

func (index *Index) AST(node schema.NodeID) []schema.NodeID       { return index.ast.Out(node) }
func (index *Index) Members(method schema.NodeID) []schema.NodeID { return index.members.Out(method) }
func (index *Index) Argument(call schema.NodeID, position int32) schema.NodeID {
	for _, node := range index.AST(call) {
		if index.Graph.Int(node, schema.ArgumentIndex) == position {
			cursor := index.Graph.Out(call, schema.Argument)
			for cursor.Next() {
				if cursor.Node() == node {
					return node
				}
			}
		}
	}
	return 0
}
func (index *Index) Arguments(call schema.NodeID) []schema.NodeID {
	var result []schema.NodeID
	cursor := index.Graph.Out(call, schema.Argument)
	for cursor.Next() {
		result = append(result, cursor.Node())
	}
	sort.Slice(result, func(i, j int) bool {
		return index.Graph.Uint(result[i], schema.Order) < index.Graph.Uint(result[j], schema.Order)
	})
	return result
}

func Pair(source, target schema.NodeID) uint64 { return uint64(source)<<32 | uint64(target) }

type Relation struct {
	Offsets []uint32
	Targets []schema.NodeID
	// Labels, when set, holds the interned property of the edge to each target; it is filled by
	// LoadLabeledRelationWhere and carried through ReverseContext.
	Labels []schema.StringID
}

func BuildRelation(count uint32, pairs []uint64) Relation {
	sort.Slice(pairs, func(i, j int) bool { return pairs[i] < pairs[j] })
	relation := Relation{Offsets: make([]uint32, int(count)+2), Targets: make([]schema.NodeID, 0, len(pairs))}
	var previous uint64
	for i, pair := range pairs {
		if i > 0 && pair == previous {
			continue
		}
		previous = pair
		source, target := schema.NodeID(pair>>32), schema.NodeID(pair)
		relation.Offsets[source+1]++
		relation.Targets = append(relation.Targets, target)
	}
	for i := 1; i < len(relation.Offsets); i++ {
		relation.Offsets[i] += relation.Offsets[i-1]
	}
	return relation
}

// Span returns the positions in Targets, and in Labels, of the edges that leave node.
func (relation Relation) Span(node schema.NodeID) (first, end uint32) {
	if uint64(node)+1 >= uint64(len(relation.Offsets)) {
		return 0, 0
	}
	return relation.Offsets[node], relation.Offsets[node+1]
}

func (relation Relation) Out(node schema.NodeID) []schema.NodeID {
	if uint64(node)+1 >= uint64(len(relation.Offsets)) {
		return nil
	}
	return relation.Targets[relation.Offsets[node]:relation.Offsets[node+1]]
}
func (relation Relation) Reverse(count uint32) Relation {
	pairs := make([]uint64, 0, len(relation.Targets))
	for node := schema.NodeID(1); uint32(node) <= count; node++ {
		for _, target := range relation.Out(node) {
			pairs = append(pairs, Pair(target, node))
		}
	}
	return BuildRelation(count, pairs)
}
func LoadRelation(store *graph.Graph, kind schema.EdgeKind) Relation {
	var pairs []uint64
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		cursor := store.Out(node, kind)
		for cursor.Next() {
			pairs = append(pairs, Pair(node, cursor.Node()))
		}
	}
	return BuildRelation(store.NodeCount(), pairs)
}

// LoadRelationContext copies an already sorted CSR in linear time; unlike
// BuildRelation, it needs no edge sorting or pair staging.
func LoadRelationContext(ctx context.Context, store *graph.Graph, kind schema.EdgeKind) (Relation, error) {
	relation := Relation{Offsets: make([]uint32, int(store.NodeCount())+2)}
	var total uint32
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		if uint32(node)&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return Relation{}, err
			}
		}
		cursor := store.Out(node, kind)
		total += uint32(cursor.Count())
		relation.Offsets[node+1] = total
	}
	relation.Targets = make([]schema.NodeID, 0, total)
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		if uint32(node)&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return Relation{}, err
			}
		}
		cursor := store.Out(node, kind)
		for cursor.Next() {
			relation.Targets = append(relation.Targets, cursor.Node())
		}
	}
	return relation, ctx.Err()
}

// LoadRelationWhere is LoadRelationContext restricted to the edges whose
// property string satisfies keep. The empty string stands for "no property".
func LoadRelationWhere(ctx context.Context, store *graph.Graph, kind schema.EdgeKind, keep func(property string) bool) (Relation, error) {
	return loadRelationWhere(ctx, store, kind, keep, false)
}

// LoadLabeledRelationWhere is LoadRelationWhere that also records the property of each edge in
// Relation.Labels.
func LoadLabeledRelationWhere(ctx context.Context, store *graph.Graph, kind schema.EdgeKind, keep func(property string) bool) (Relation, error) {
	return loadRelationWhere(ctx, store, kind, keep, true)
}

func loadRelationWhere(ctx context.Context, store *graph.Graph, kind schema.EdgeKind, keep func(property string) bool, labeled bool) (Relation, error) {
	decisions := make(map[schema.StringID]bool)
	wanted := func(property schema.StringID) bool {
		decision, known := decisions[property]
		if !known {
			decision = keep(store.InternedString(property))
			decisions[property] = decision
		}
		return decision
	}
	relation := Relation{Offsets: make([]uint32, int(store.NodeCount())+2)}
	var total uint32
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		if uint32(node)&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return Relation{}, err
			}
		}
		cursor := store.Out(node, kind)
		for cursor.Next() {
			if wanted(cursor.Property()) {
				total++
			}
		}
		relation.Offsets[node+1] = total
	}
	relation.Targets = make([]schema.NodeID, 0, total)
	if labeled {
		relation.Labels = make([]schema.StringID, 0, total)
	}
	for node := schema.NodeID(1); uint32(node) <= store.NodeCount(); node++ {
		cursor := store.Out(node, kind)
		for cursor.Next() {
			if wanted(cursor.Property()) {
				relation.Targets = append(relation.Targets, cursor.Node())
				if labeled {
					relation.Labels = append(relation.Labels, cursor.Property())
				}
			}
		}
	}
	return relation, ctx.Err()
}

func (relation Relation) ReverseContext(ctx context.Context, count uint32) (Relation, error) {
	reverse := Relation{Offsets: make([]uint32, int(count)+2), Targets: make([]schema.NodeID, len(relation.Targets))}
	if relation.Labels != nil {
		reverse.Labels = make([]schema.StringID, len(relation.Targets))
	}
	for i, target := range relation.Targets {
		if i&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return Relation{}, err
			}
		}
		reverse.Offsets[target+1]++
	}
	for i := 1; i < len(reverse.Offsets); i++ {
		reverse.Offsets[i] += reverse.Offsets[i-1]
	}
	positions := append([]uint32(nil), reverse.Offsets...)
	for source := schema.NodeID(1); uint32(source) <= count; source++ {
		if uint32(source)&4095 == 0 {
			if err := ctx.Err(); err != nil {
				return Relation{}, err
			}
		}
		first, end := relation.Span(source)
		for position := first; position < end; position++ {
			target := relation.Targets[position]
			reverse.Targets[positions[target]] = source
			if relation.Labels != nil {
				reverse.Labels[positions[target]] = relation.Labels[position]
			}
			positions[target]++
		}
	}
	return reverse, ctx.Err()
}
