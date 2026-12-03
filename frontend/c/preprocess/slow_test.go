package preprocess

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestPathologicalInputsStayFast(tester *testing.T) {
	for name, source := range map[string]string{
		"unterminated_calls":   "#define F(a) a\n" + strings.Repeat("F(", 1500),
		"deep_parentheses":     "#define F(a) a\nF(" + strings.Repeat("(", 2000) + strings.Repeat(")", 2000) + ")\n",
		"many_defines":         strings.Repeat("#define A 1\n", 2000),
		"long_line":            strings.Repeat("a ", 2000),
		"nested_conditionals":  strings.Repeat("#if 1\n", 1000) + strings.Repeat("#endif\n", 1000),
		"paste_chain":          "#define C(a,b) a##b\n" + strings.Repeat("C(", 500) + "x,y" + strings.Repeat(",z)", 500) + "\n",
		"argument_explosion":   "#define F(a) a a a a\n#define G(a) F(F(F(a)))\nG(G(1))\n",
		"self_referential_arg": "#define F(a) F(a)\nF(F(F(F(1))))\n",
	} {
		tester.Run(name, func(tester *testing.T) {
			start := time.Now()
			pp := New(Config{MaxExpansions: 20_000, MaxTokens: 200_000, MaxOutputBytes: 1 << 20})
			_, _ = pp.Process(context.Background(), "main.c", "main.c", []byte(source), nil)
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				tester.Fatalf("took %v", elapsed)
			}
		})
	}
}
