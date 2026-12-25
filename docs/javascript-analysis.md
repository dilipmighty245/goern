# JavaScript analysis (stage 1: base AST, stage 2: passes)

`goern parse <dir> --language javascript` (aliases `js`, `jsx`, `jssrc`) builds a
Joern-shaped base graph in the style of jssrc2cpg: language `JSSRC`, files
`.js .jsx .mjs .cjs .ts .tsx .mts .cts`, grammars tree-sitter-javascript and tree-sitter-typescript
(cgo only). `--language typescript` (aliases `ts`, `tsx`) is the same frontend and passes; the
language stays `JSSRC`, as in jssrc2cpg.

Shapes follow jssrc2cpg: `:program` method per file, dynamic calls with
`<unknownFullName>` and the callee as receiver, `<operator>.*` names (including
jssrc2cpg's quirks), block lowering of object/array literals, `new`, destructuring,
for-in/of, classes with synthetic constructors, imports/exports as UNKNOWN nodes.

TypeScript: a declared type becomes TYPE_FULL_NAME (`string`, `number`, `boolean` as
`__ecma.String/Number/Boolean`, a named or generic type by its name, anything else `ANY`), on
parameters, returns, locals and members. Interfaces, enums and type aliases are TYPE_DECLs with MEMBERs;
`as`, `<T>x` and `satisfies` are `<operator>.cast`, `x!` is `<operator>.notNullAssert`; parameter
properties become members plus `this.x = x`; `declare`, namespaces and abstract classes are lowered.
Differential against Joern v4.0.690 on 22 TypeScript cases (`passes/tscases_test.go` programs):
source-to-sink pairs agree on 22 of 22.
TypeScript limits: decorators and `implements` are not recorded, an enum has no `<clinit>`
initialisation, there is no type checker (no inference, no resolution through `.d.ts` or tsconfig paths).

Limits (honest): no type recovery or dependency nodes;
JSX is UNKNOWN nodes (no TEMPLATE_DOM kind). The pipeline reserves 768 staging
bytes per source byte for JavaScript (`Frontend.StagingPerByte`; 256 for the other languages);
a file that still exceeds it degrades to coarse UNKNOWN leaves with a `staging_budget` marker
(see `frontend/javascript/budget.go`).
Deviations: array element call named `push` (Joern `""`), `ANY` type not written.
Not full Joern parity.

## Stage 2: passes

```sh
goern parse src --language javascript --with-dataflow -o js.cpg
goern query flows js.cpg --source-name source --sink-name sink
```

Layer `javascript_dataflow`, linker pass `js-linker` (`passes/jslink.go`, CFG in `passes/jscfg.go` and `passes/javacfg.go`),
`capabilities` lists `javascript` under `analysis_languages`. The passes are the ones the C, Python, Go and Java frontends
use: CFG, REF, CALL, CDG, reaching definitions, then the taint search. `scan` still exits 3 for JavaScript: there are no JavaScript rules.

- **Identifiers (REF)** refer to the nearest enclosing declaration by name: a local of an enclosing block, a parameter, then the
  scopes of the functions a closure is written in, up to the module. Declaration order is ignored (`var` and function
  declarations are hoisted).
- **Calls** of a plain name refer to the functions assigned to the variable of that name, or else the functions of that name;
  `x.m(...)` to every function named `m`; `new A(...)` to the constructors of classes named `A` and the functions named `A`. A name
  shared by more than `--max-candidates` callees stays unresolved (`UnknownCall`, as for the other languages).
- **Modules** (`passes/jsmodules.go`): a variable bound by `import` or assigned `require("m")` (or a member of one, so
  `const { a } = require("m")` and `require("m").f()` count) keeps the module it came from. A call through it reaches only the
  functions of the file the specifier names: `./x` and `../x` are tried as written, with `.js .mjs .cjs .jsx`, and as
  `x/index.*`. A renamed import (`import { a as b }`) calls `a`. A specifier that names no analyzed file (a package) leaves the
  call unresolved; a file that defines no such function (a re-export) leaves the candidates by name. Default and `*` imports
  filter the callees by the name written at the call.
- **Control flow** follows jssrc2cpg's lowering: `switch` is a flat list of `case` and `default` JUMP_TARGETs, `for-in` and
  `for-of` are a block ending in a while loop, a labeled statement is a JUMP_TARGET before it, and `for` without a condition has a
  literal `true`. try, catch, finally and throw are built by the shared code.
- **Data flow**: a variable captured by a closure and a module variable used by a function are shared through context-free heap
  edges (as C++ lambdas). `new A(x)` is a call of the constructor, which may store into the new object.

Deviations from Joern, from `compare.py differential --languages javascript` (74 programs, `docs/comparison.md`): Goern reaches a
`catch` from its `try`, leaves the outer loop at `break label` and shares module variables between functions; Joern does none of
the three. Neither tool follows a function value that is returned or passed as an argument (`callback_argument`).

Tests: `passes/jscases_test.go` (74 flow programs, also exported to the differential), `internal/cli/javascript_test.go`.
