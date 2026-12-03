package intern

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"goern/cpg/schema"
)

func TestInternDeduplicatesAndOwnsBytes(tester *testing.T) {
	builder := New(0, 0)
	values := []string{"", "alpha", "alpha", "βeta", "a\x00b", "\xff\xfe", strings.Repeat("x", 10000)}
	ids := make([]schema.StringID, len(values))
	for i, value := range values {
		id, err := builder.Intern(value)
		if err != nil {
			tester.Fatal(err)
		}
		ids[i] = id
	}
	mutable := []byte("owned")
	id, err := builder.Intern(string(mutable))
	if err != nil {
		tester.Fatal(err)
	}
	mutable[0] = 'X'
	table, err := builder.Freeze()
	if err != nil {
		tester.Fatal(err)
	}
	for i, value := range values {
		if table.At(ids[i]) != value {
			tester.Fatalf("string %d changed", i)
		}
	}
	if ids[1] != ids[2] || table.At(id) != "owned" || table.Len() != 7 || table.At(999) != "" {
		tester.Fatalf("deduplication or ownership failed: ids=%v strings=%d", ids, table.Len())
	}
	if table.ByteLen() != uint32(len("alphaβetaa\x00b\xff\xfeowned")+10000) {
		tester.Fatal("duplicate string bytes stored")
	}
	if _, err := builder.Intern("later"); !errors.Is(err, ErrFrozen) {
		tester.Fatalf("mutation after freeze: %v", err)
	}
	if _, err := builder.Freeze(); !errors.Is(err, ErrFrozen) {
		tester.Fatalf("second freeze: %v", err)
	}
}

func TestGrowthAndCollisions(tester *testing.T) {
	builder := New(0, 0)
	const count = 12000
	for i := 0; i < count; i++ {
		value := fmt.Sprintf("symbol-%d", i)
		id, err := builder.Intern(value)
		if err != nil || id != schema.StringID(i+1) {
			tester.Fatalf("insert %d: %d %v", i, id, err)
		}
	}
	for i := count - 1; i >= 0; i-- {
		id, err := builder.Intern(fmt.Sprintf("symbol-%d", i))
		if err != nil || id != schema.StringID(i+1) {
			tester.Fatalf("lookup after rehash %d: %d %v", i, id, err)
		}
	}
	if len(builder.buckets) < count || len(builder.offsets) != count+2 {
		tester.Fatal("index growth failed")
	}
}

func TestViewValidation(tester *testing.T) {
	for _, offsets := range [][]uint32{nil, {0}, {1, 1}, {0, 1}, {0, 0, 4}, {0, 0, 2, 1}, {0, 0, 0, 1}} {
		if _, err := View([]byte("a"), offsets); err == nil {
			tester.Fatalf("accepted invalid offsets %v", offsets)
		}
	}
	table, err := View([]byte("ab"), []uint32{0, 0, 1, 2})
	if err != nil || table.At(1) != "a" || table.At(2) != "b" {
		tester.Fatalf("valid table: %v", err)
	}
	var output bytes.Buffer
	if count, err := table.WriteOffsetsTo(&output); err != nil || count != 16 {
		tester.Fatalf("offset serialization: %d %v", count, err)
	}
	if count, err := table.WriteDataTo(&output); err != nil || count != 2 || output.String()[16:] != "ab" {
		tester.Fatalf("data serialization: %d %v", count, err)
	}
}

func TestDuplicateInternAllocatesNothing(tester *testing.T) {
	builder := New(1, 16)
	_, _ = builder.Intern("same identifier")
	allocations := testing.AllocsPerRun(1000, func() { _, _ = builder.Intern("same identifier") })
	if allocations != 0 {
		tester.Fatalf("duplicate insertion allocated: %f", allocations)
	}
}

func FuzzIntern(fuzzer *testing.F) {
	fuzzer.Add("hello", "world")
	fuzzer.Add("", "\x00\xff")
	fuzzer.Fuzz(func(tester *testing.T, first, second string) {
		builder := New(0, 0)
		firstID, err := builder.Intern(first)
		if err != nil {
			tester.Fatal(err)
		}
		secondID, err := builder.Intern(second)
		if err != nil {
			tester.Fatal(err)
		}
		repeatedID, err := builder.Intern(first)
		if err != nil || repeatedID != firstID || (first == second) != (firstID == secondID) {
			tester.Fatal("unstable identity")
		}
		table, err := builder.Freeze()
		if err != nil || table.At(firstID) != first || table.At(secondID) != second {
			tester.Fatal("string bytes changed")
		}
	})
}
