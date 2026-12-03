package intern

import (
	"strconv"
	"testing"

	"goern/cpg/schema"
)

var benchmarkID schema.StringID

func BenchmarkDuplicate(basis *testing.B) {
	builder := New(1, 64)
	_, _ = builder.Intern("package.module.handler")
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		benchmarkID, _ = builder.Intern("package.module.handler")
	}
}

func BenchmarkUnique100K(basis *testing.B) {
	values := make([]string, 100000)
	for i := range values {
		values[i] = "symbol-" + strconv.Itoa(i)
	}
	basis.ReportAllocs()
	basis.ResetTimer()
	for i := 0; i < basis.N; i++ {
		builder := New(uint32(len(values)), 1200000)
		for _, value := range values {
			if _, err := builder.Intern(value); err != nil {
				basis.Fatal(err)
			}
		}
		if _, err := builder.Freeze(); err != nil {
			basis.Fatal(err)
		}
	}
}
