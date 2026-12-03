package schema

import "testing"

func TestKindNames(tester *testing.T) {
	seen := make(map[string]bool)
	for kind := NodeKind(1); kind < NodeKindCount; kind++ {
		name := kind.String()
		parsed, ok := ParseNodeKind(name)
		if !ok || parsed != kind || seen[name] {
			tester.Fatalf("invalid node name round trip: %d %q", kind, name)
		}
		seen[name] = true
	}
	clear(seen)
	for kind := EdgeKind(1); kind < EdgeKindCount; kind++ {
		name := kind.String()
		parsed, ok := ParseEdgeKind(name)
		if !ok || parsed != kind || seen[name] {
			tester.Fatalf("invalid edge name round trip: %d %q", kind, name)
		}
		seen[name] = true
	}
	if _, ok := ParseNodeKind("PARAMETER"); ok {
		tester.Fatal("parameters must use the canonical METHOD_PARAMETER_IN/OUT labels")
	}
	if _, ok := ParseEdgeKind("missing"); ok || NodeKind(255).Valid() || EdgeKind(255).Valid() {
		tester.Fatal("invalid kinds accepted")
	}
	if len(nodeNames) != int(NodeKindCount) || len(edgeNames) != int(EdgeKindCount) {
		tester.Fatal("kind name tables are incomplete")
	}
}

func TestPropertyBounds(tester *testing.T) {
	if StringProperty(0).Valid() || StringPropertyCount.Valid() ||
		UintProperty(0).Valid() || UintPropertyCount.Valid() ||
		IntProperty(0).Valid() || IntPropertyCount.Valid() ||
		ByteProperty(0).Valid() || BytePropertyCount.Valid() {
		tester.Fatal("sentinel property accepted")
	}
	if !Code.Valid() || !Order.Valid() || !ArgumentIndex.Valid() || !Flags.Valid() {
		tester.Fatal("valid property rejected")
	}
}
