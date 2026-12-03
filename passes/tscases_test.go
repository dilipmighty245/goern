//go:build cgo

package passes_test

import "testing"

// tsCases are small TypeScript programs in the form of the JavaScript ones: does the value of
// source() reach the first argument of the sink call on sinkLine. They are read as case.ts.
var tsCases = []flowCase{
	{"ts_annotated_parameter_and_return", "function id(x: string): string {\n    return x;\n}\nfunction f(): void {\n    const v: string = source();\n    sink(id(v));\n}\n", 6, true},
	{"ts_annotated_constant_not_tainted", "function f(): void {\n    const v: number = 0;\n    source();\n    sink(v);\n}\n", 4, false},
	{"ts_optional_and_default_parameter", "function g(a: number, b?: string, c: number = 1): string | undefined {\n    return b;\n}\nfunction f(): void {\n    sink(g(1, source()));\n}\n", 5, true},
	{"ts_as_assertion", "function f(): void {\n    const v = source() as string;\n    sink(v);\n}\n", 3, true},
	{"ts_angle_bracket_assertion", "function f(): void {\n    const v = <string>source();\n    sink(v);\n}\n", 3, true},
	{"ts_non_null_assertion", "function f(): void {\n    const v = source()!;\n    sink(v);\n}\n", 3, true},
	{"ts_satisfies", "function f(): void {\n    const v = source() satisfies string;\n    sink(v);\n}\n", 3, true},
	{"ts_optional_chaining", "function f(o?: { x: string }): void {\n    o = { x: source() };\n    sink(o?.x);\n}\n", 3, true},
	{"ts_generic_function", "function id<T>(x: T): T {\n    return x;\n}\nfunction f(): void {\n    const v = id<string>(source());\n    sink(v);\n}\n", 6, true},
	{"ts_parameter_property", "class A {\n    constructor(private readonly secret: string) {}\n    get(): string {\n        return this.secret;\n    }\n}\nfunction f(): void {\n    const a = new A(source());\n    sink(a.get());\n}\n", 9, true},
	{"ts_class_fields_and_modifiers", "class A {\n    private x: string = \"\";\n    public set(v: string): void {\n        this.x = v;\n    }\n    public get(): string {\n        return this.x;\n    }\n}\nfunction f(): void {\n    const a = new A();\n    a.set(source());\n    sink(a.get());\n}\n", 13, true},
	{"ts_abstract_class", "abstract class B {\n    abstract run(x: string): string;\n    twice(x: string): string {\n        return this.run(x);\n    }\n}\nfunction f(b: B): void {\n    sink(b.twice(source()));\n}\n", 8, true},
	{"ts_interface_is_skipped", "interface I {\n    x: string;\n    m(a: number): void;\n}\nfunction f(i: I): void {\n    i.x = source();\n    sink(i.x);\n}\n", 7, true},
	{"ts_type_alias_is_skipped", "type S = string | number;\nfunction f(): void {\n    const v: S = source();\n    sink(v);\n}\n", 4, true},
	{"ts_enum_member", "enum E {\n    A = 1,\n    B,\n}\nfunction f(): void {\n    const v = E.A;\n    source();\n    sink(v);\n}\n", 8, false},
	{"ts_async_await", "async function g(): Promise<string> {\n    return source();\n}\nasync function f(): Promise<void> {\n    const v = await g();\n    sink(v);\n}\n", 6, true},
	{"ts_arrow_with_types", "const f = (x: string): string => x;\nfunction h(): void {\n    sink(f(source()));\n}\n", 3, true},
	{"ts_declare_and_overload", "declare function ext(x: string): string;\nfunction o(x: string): string;\nfunction o(x: number): number;\nfunction o(x: any): any {\n    return x;\n}\nfunction f(): void {\n    sink(o(source()));\n}\n", 8, true},
	{"ts_namespace", "namespace N {\n    export function id(x: string): string {\n        return x;\n    }\n}\nfunction f(): void {\n    sink(N.id(source()));\n}\n", 7, true},
	{"ts_decorator", "function d(t: any): void {}\n@d\nclass A {\n    @d m(x: string): string {\n        return x;\n    }\n}\nfunction f(): void {\n    sink(new A().m(source()));\n}\n", 9, true},
	{"ts_for_of_typed", "function f(xs: string[]): void {\n    xs = [source()];\n    for (const x of xs) {\n        sink(x);\n    }\n}\n", 4, true},
	{"ts_catch_annotation", "function f(): void {\n    let x: string = \"\";\n    try {\n        x = source();\n    } catch (e: unknown) {\n        sink(x);\n    }\n}\n", 6, true},
}

func TestTypeScriptDataFlow(tester *testing.T) {
	for _, test := range tsCases {
		tester.Run(test.name, func(tester *testing.T) {
			store, _ := analyzeJS(tester, []sourceFile{{"case.ts", test.code}})
			result := flow(tester, store, lastCall(store, "source"), sinkArgument(tester, store, test.sinkLine))
			if (len(result.Paths) > 0) != test.want {
				tester.Fatalf("paths=%d want flow=%v", len(result.Paths), test.want)
			}
		})
	}
}
