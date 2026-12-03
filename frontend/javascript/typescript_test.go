//go:build cgo

package javascript

import (
	"reflect"
	"testing"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func parseTS(tester testing.TB, code string) *graph.Graph { return parseFile(tester, "a.ts", code) }

func TestTypeScriptDeclaredTypes(tester *testing.T) {
	store := parseTS(tester, `function f(a: string, b: number, c: Foo, d, e?: boolean): Bar { const x: number = 1; let y = 2; return c; }
`)
	want := map[string]string{"a": "__ecma.String", "b": "__ecma.Number", "c": "Foo", "d": "ANY", "e": "__ecma.Boolean"}
	for name, typeName := range want {
		var got []string
		for _, id := range namedNodes(store, schema.MethodParameterIn, name) {
			got = append(got, store.String(id, schema.TypeFullName))
		}
		if len(got) != 1 || got[0] != typeName {
			tester.Errorf("parameter %s: %v want %s", name, got, typeName)
		}
	}
	if got := store.String(one(tester, store, schema.Local, "x"), schema.TypeFullName); got != "__ecma.Number" {
		tester.Errorf("local x %q", got)
	}
	if got := store.String(one(tester, store, schema.Local, "y"), schema.TypeFullName); got != "ANY" {
		tester.Errorf("local y %q", got)
	}
	var returns []string
	for _, id := range children(store, one(tester, store, schema.Method, "f")) {
		if store.NodeKind(id) == schema.MethodReturn {
			returns = append(returns, store.String(id, schema.TypeFullName))
		}
	}
	if len(returns) != 1 || returns[0] != "Bar" {
		tester.Errorf("return %v", returns)
	}
}

func TestTypeScriptTypeDeclarations(tester *testing.T) {
	store := parseTS(tester, `interface I { x: string; m(a: number): void; }
enum E { A = 1, B }
type S = string | number;
abstract class C { abstract run(): void; constructor(private readonly p: string, public q = 1) {} }
`)
	for _, name := range []string{"I", "E", "S", "C"} {
		one(tester, store, schema.TypeDecl, name)
	}
	var members []string
	for _, id := range children(store, one(tester, store, schema.TypeDecl, "I")) {
		if store.NodeKind(id) == schema.Member {
			members = append(members, store.String(id, schema.Name))
		}
	}
	if len(members) != 2 {
		tester.Errorf("interface members %v", members)
	}
	var enum []string
	for _, id := range children(store, one(tester, store, schema.TypeDecl, "E")) {
		if store.NodeKind(id) == schema.Member {
			enum = append(enum, store.String(id, schema.Name))
		}
	}
	if len(enum) != 2 {
		tester.Errorf("enum members %v", enum)
	}
	// Parameter properties are members of the class and are assigned in the constructor.
	var fields []string
	for _, id := range children(store, one(tester, store, schema.TypeDecl, "C")) {
		if store.NodeKind(id) == schema.Member {
			fields = append(fields, store.String(id, schema.Name))
		}
	}
	if !reflect.DeepEqual(fields, []string{"p", "q", "run"}) {
		tester.Errorf("class members %v", fields)
	}
	var assigned int
	for _, id := range calls(store, "<operator>.assignment") {
		if code := codeOf(store, id); code == "this.p = p" || code == "this.q = q" {
			assigned++
		}
	}
	if assigned != 2 {
		tester.Errorf("parameter property assignments %d", assigned)
	}
}

func TestTypeScriptCastsAndAssertions(tester *testing.T) {
	store := parseTS(tester, `const a = f() as string;
const b = <number>f();
const c = f()!;
const d = f() satisfies Foo;
`)
	if len(calls(store, "<operator>.cast")) != 3 {
		tester.Errorf("cast calls %d", len(calls(store, "<operator>.cast")))
	}
	if len(calls(store, "<operator>.notNullAssert")) != 1 {
		tester.Errorf("notNullAssert calls %d", len(calls(store, "<operator>.notNullAssert")))
	}
}

func TestTypeScriptEveryConstructIsLowered(tester *testing.T) {
	store := parseTS(tester, tsCoverage)
	first, end := store.NodeRange(schema.Unknown)
	for id := first; id < end; id++ {
		if kind := store.String(id, schema.ParserTypeName); kind != "import_statement" && kind != "export_statement" && kind != "import_alias" {
			tester.Errorf("unknown construct %q", kind)
		}
	}
}

func TestTypeScriptExtensions(tester *testing.T) {
	for _, name := range []string{"a.ts", "a.tsx", "a.mts", "a.cts"} {
		code := "const x: number = 1;\n"
		if name == "a.tsx" {
			code = "const x = <div id=\"a\">{1}</div>;\n"
		}
		store := parseFile(tester, name, code)
		one(tester, store, schema.Method, ":program")
	}
}

const tsCoverage = `import type { T } from "./t";
export interface I<T extends object = {}> extends J { readonly x?: string; [k: string]: any; m<U>(a: U): void; new (a: number): I; (b: string): void }
export enum E { A = 1, B = "b", C = A | 2 }
const enum F { X }
declare enum G { Y }
export type S<T> = T extends string ? "s" : never;
type M = { [K in keyof I]?: I[K] };
declare const dc: number;
declare function df(a: number): string;
declare module "m" { export const z: number; }
declare global { interface Window { w: number } }
namespace N { export const n = 1; export namespace Inner { export function g() {} } }
module Old { export let o = 1; }
abstract class A<T> extends B<T> implements I, J {
  private readonly p: string = "";
  protected static s?: number;
  declare d: number;
  abstract m(): void;
  abstract get v(): number;
  constructor(public a: string, private b = 2) { super(); }
  @dec method<U>(this: A<T>, x: U, ...rest: number[]): U { return x; }
  [key: string]: any;
  static { A.s = 1; }
  get acc(): number { return 1; }
  set acc(v: number) {}
  override o(): void {}
  accessor z = 1;
}
function over(a: string): string;
function over(a: number): number;
function over(a: any): any { return a as unknown as string; }
const arrow = async <T,>(x: T): Promise<T> => x!;
let t: [a: string, b?: number] = ["a"];
let u = <const>["a"];
let w = { a: 1 } as const;
let v = over("a") satisfies string;
let fn: (x: number) => void = (x) => {};
let ctor: new () => A<number>;
let o = a?.b!.c?.[0]?.(1);
function assertIt(x: unknown): asserts x is string {}
function guard(x: unknown): x is string { return typeof x === "string"; }
let un: unique symbol;
let imp: import("x").Y;
let q: typeof dc;
label: for (const k of [1] as number[]) { break label; }
export default class {}
export = N;
import fs = require("fs");
import Alias = N.Inner;
export as namespace Lib;
try { throw 1 } catch (e: unknown) {}
for (let i: number = 0; i < 1; i++) {}
function dflt(this: Window, { a, b }: { a: number; b: string } = { a: 1, b: "" }, [c]: number[] = []) {}
@dec class D { @dec() prop = 1; constructor(@inject() private s: S) {} }
`
