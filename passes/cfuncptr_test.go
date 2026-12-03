//go:build cgo

package passes_test

import "testing"

// A call through a function pointer reaches the functions whose address flows
// to the pointer: Joern leaves such calls unresolved.
func TestCFunctionPointerCalls(tester *testing.T) {
	for _, test := range []struct {
		name  string
		files []sourceFile
		sink  uint32
		want  bool
	}{
		{"variable_initialized_with_a_function", []sourceFile{{"a.c", "void handler(int x) {\n    sink(x);\n}\nvoid run(void) {\n    void (*fp)(int) = handler;\n    fp(source());\n}\n"}}, 2, true},
		{"address_of_function", []sourceFile{{"a.c", "void handler(int x) {\n    sink(x);\n}\nvoid run(void) {\n    void (*fp)(int);\n    fp = &handler;\n    fp(source());\n}\n"}}, 2, true},
		{"explicit_dereference_call", []sourceFile{{"a.c", "void handler(int x) {\n    sink(x);\n}\nvoid run(void) {\n    void (*fp)(int) = handler;\n    (*fp)(source());\n}\n"}}, 2, true},
		{"either_assignment_may_hold", []sourceFile{{"a.c", "void a(int x) {\n}\nvoid b(int x) {\n    sink(x);\n}\nvoid run(int c) {\n    void (*fp)(int) = a;\n    if (c) fp = b;\n    fp(source());\n}\n"}}, 4, true},
		{"function_never_assigned_to_the_pointer", []sourceFile{{"a.c", "void a(int x) {\n}\nvoid never(int x) {\n    sink(x);\n}\nvoid other(void) {\n    never(1);\n}\nvoid run(void) {\n    void (*fp)(int) = a;\n    fp(source());\n}\n"}}, 4, false},
		{"struct_field_assigned", []sourceFile{{"a.c", "struct ops { void (*run)(int); void (*stop)(int); };\nvoid handler(int x) {\n    sink(x);\n}\nvoid go(struct ops *o) {\n    o->run = handler;\n    o->run(source());\n}\n"}}, 3, true},
		{"designated_initializer", []sourceFile{{"a.c", "struct ops { void (*run)(int); void (*stop)(int); };\nvoid handler(int x) {\n    sink(x);\n}\nstruct ops table = { .run = handler };\nvoid go(void) {\n    table.run(source());\n}\n"}}, 3, true},
		{"another_field_is_not_a_target", []sourceFile{{"a.c", "struct ops { void (*run)(int); void (*stop)(int); };\nvoid handler(int x) {\n    sink(x);\n}\nvoid other(int x) {\n}\nstruct ops table = { .run = other, .stop = handler };\nvoid go(void) {\n    table.run(source());\n}\n"}}, 3, false},
		{"callback_parameter", []sourceFile{{"a.c", "void handler(int x) {\n    sink(x);\n}\nvoid apply(void (*cb)(int), int v) {\n    cb(v);\n}\nvoid run(void) {\n    apply(handler, source());\n}\n"}}, 2, true},
		{"array_of_function_pointers", []sourceFile{{"a.c", "void a(int x) {\n    sink(x);\n}\nvoid b(int x) {\n}\nvoid (*table[2])(int) = { a, b };\nvoid run(int i) {\n    table[i](source());\n}\n"}}, 2, true},
		{"unknown_pointer_falls_back_to_matching_arity", []sourceFile{{"a.c", "void one(int x) {\n    sink(x);\n}\nvoid two(int x, int y) {\n    sink(y);\n}\nvoid keep(void) {\n    void (*p)(int) = one;\n    void (*q)(int, int) = two;\n}\nvoid run(void (*cb)(int)) {\n    cb(source());\n}\n"}}, 2, true},
		{"fallback_ignores_other_arity", []sourceFile{{"a.c", "void one(int x) {\n}\nvoid two(int x, int y) {\n    sink(y);\n}\nvoid keep(void) {\n    void (*p)(int) = one;\n    void (*q)(int, int) = two;\n}\nvoid run(void (*cb)(int)) {\n    cb(source());\n}\n"}}, 4, false},
		{"return_value_of_a_pointer_call", []sourceFile{{"a.c", "int id(int x) {\n    return x;\n}\nvoid run(void) {\n    int (*fp)(int) = id;\n    sink(fp(source()));\n}\n"}}, 6, true},
		{"stored_in_a_global_pointer", []sourceFile{{"a.c", "void handler(int x) {\n    sink(x);\n}\nvoid (*hook)(int);\nvoid install(void) {\n    hook = handler;\n}\nvoid run(void) {\n    hook(source());\n}\n"}}, 2, true},
	} {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeC(tester, test.files)
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sink))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want %v", len(result.Paths), test.want)
			}
		})
	}
}

func TestCFunctionPointerCountsAndCap(tester *testing.T) {
	code := "void keep(void) {\n"
	for i := 0; i < 12; i++ {
		code += "    void (*p" + string(rune('a'+i)) + ")(int) = f" + string(rune('a'+i)) + ";\n"
	}
	code += "}\n"
	for i := 0; i < 12; i++ {
		code += "void f" + string(rune('a'+i)) + "(int x) {\n}\n"
	}
	code += "void run(void (*cb)(int)) {\n    cb(1);\n}\nvoid direct(void) {\n    void (*q)(int) = fa;\n    q(2);\n}\n"
	_, report := analyzeC(tester, []sourceFile{{"a.c", code}})
	// q(2) has one candidate; cb(1) has twelve address-taken candidates, more than the cap of eight.
	if report.IndirectCallsResolved != 1 || report.IndirectCallsUnresolved != 1 || report.CandidateCapHits != 1 {
		tester.Fatalf("resolved=%d unresolved=%d capHits=%d", report.IndirectCallsResolved, report.IndirectCallsUnresolved, report.CandidateCapHits)
	}
}
