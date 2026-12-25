# C and C++ frontend and analysis

Goern analyzes C with the pinned Tree-sitter C grammar (`tree-sitter-c` v0.24.1, CGo builds only) and C++ with
`tree-sitter-cpp` v0.23.4, in one frontend as in Joern's c2cpg (language `NEWC`, grammar chosen per file; see *C++*). Both use their own
preprocessor, c2cpg-shaped lowering, the same CFG/REF/CALL/CDG/reaching-definition passes as Python (extended
for C), a taint search over the result, and a `scan` catalog that ports Joern's C queries. Joern's c2cpg and
dataflowengineoss are the reference; every difference is listed under *Differences from Joern*.

```sh
goern parse src --language c --with-dataflow -I include -D CONFIG_X=1 -o c.cpg
goern query flows c.cpg --source-name getenv --sink-name system
goern scan src --language c --tags all --format sarif
```

## Preprocessing (`frontend/c/preprocess`)

Each file is preprocessed before parsing, as c2cpg gets from Eclipse CDT. The package is pure Go, safe for
concurrent use and fuzzed.

- **Macros:** object-like and function-like, variadic (`__VA_ARGS__`, GNU `args...` and `, ## __VA_ARGS__`), `#`
  and `##`, recursion handled by the rule that a macro is not expanded inside itself, multi-line invocations.
  `__LINE__`, `__FILE__`, `__COUNTER__`, `__INCLUDE_LEVEL__` are built in; `__DATE__`/`__TIME__` are fixed for
  determinism. The default macros are c2cpg's (`DefaultDefines`: GCC 13 standard-type macros, MSVC `__int64`,
  `_Alignas`, `_Thread_local`, calling conventions) plus `__STDC__`, `__STDC_VERSION__`, `__GNUC__`.
- **Conditionals:** `#if`/`#ifdef`/`#ifndef`/`#elif`/`#else`/`#endif` with a full integer expression evaluator,
  `defined`, `__has_include`, and the compiler probes (`__has_attribute`, `__has_builtin`, `__has_feature`,
  `__building_module`, ...), which answer no. A malformed directive is reported and skipped.
- **Inactive code:** with no `-D` and no compilation database, the inactive branches are *kept* in the parsed
  text, as c2cpg does (CDT's `OPTION_PARSE_INACTIVE_CODE`); macros and includes inside them have no effect. With
  `-D`, `-U` or a compilation database the inactive branches are removed. `report.conditionals` says which.
- **Includes:** the including file's directory (quoted), `-iquote`, `-I`, `-isystem`, then, as c2cpg's header
  finder does, a unique header of that name or path suffix anywhere in the project. `#include_next`, `#pragma once`,
  macro operands (`#include HEADER`), recursive includes (reported, skipped) and `__has_include` work. Headers are
  read for their macros only; their text is not emitted. `--with-include-auto-discovery` asks the C compiler for its
  system directories (`cc -E -Wp,-v -xc /dev/null`, no shell). Include names that nothing resolved are listed in
  `report.unresolved_includes`, most frequent first; supply `-I` for them.
- **Compilation database:** `--compilation-database compile_commands.json` applies each file's `-D`, `-U`, `-I`,
  `-iquote` and `-isystem` (with or without a space; `command` strings are split with shell quoting rules, never run).
- **Positions:** the output is the original text rewritten in place. Directives, comments and inactive code become
  blanks, so every line number is the original's, and columns are too except on a line with a macro expansion,
  after the expansion (a multi-line invocation is padded back to the column where it ended).
- **Limits:** include depth 200, 256 MiB of headers, 8 million expansions, 64 million tokens, output of 32 times the
  source (at most 128 MiB) per file; a file that exceeds one is parsed as written and named in
  `report.preprocess_failures`. Include files must be regular files of at most 64 MiB.
- `--no-preprocessor` parses the text as written. C flags: `-I`, `--isystem`, `-D`, `-U`, `--compilation-database`,
  `--with-include-auto-discovery`, `--compiler`, `--no-preprocessor`.

## Graph shape

The lowering follows c2cpg: one `METHOD` per function (full name is the plain name) with `METHOD_PARAMETER_IN`
(index from 1, `...` variadic) and a linked `METHOD_PARAMETER_OUT` for each, `METHOD_RETURN`, a `BLOCK` body, a
`LOCAL` per declarator and an `<operator>.assignment` per initializer. Operators use c2cpg's names
(`indirectFieldAccess` for `->`, `indirectIndexAccess` for `[]`, `indirection`, `addressOf`, `cast`, `conditional`,
`sizeOf`, `pre`/`postIncrement`, `assignmentPlus`, ...). A call through anything but a plain name is
`<operator>.pointerCall` with the callee as receiver. Control structures: IF/ELSE, WHILE, DO, FOR, SWITCH,
CASE/DEFAULT, BREAK, CONTINUE, GOTO, and a `JUMP_TARGET` per label. Struct, union and enum bodies are `TYPE_DECL`
with `MEMBER`s; designated initializers (`.run = f`) assign to the field. File-scope variables live in a per-file
`<global>` method. Tree-sitter runs with error recovery: a region that does not parse becomes an `UNKNOWN` node of
parser type `ERROR` and the overlay report counts it (`syntax_errors`); check that count before trusting a
zero-path result.

### Type declarations and typedef names

Like c2cpg, a `typedef` makes one `TYPE_DECL` per declared name (`frontend/c/typedefs.go`): `Name`/`FullName` are the
name (C++: qualified by namespace or class), `ParserTypeName` is `type_definition`, and `AliasTypeFullName` is the
type it stands for. Spelling follows c2cpg, checked against Joern v4.0.690: `const` and the `struct`/`union`/`enum`
keyword are dropped, `volatile` is kept, builtin types are canonical (`unsigned` is `unsigned int`, `long int` is
`long`), one `*` per pointer level, an array is `int[4]`, and an earlier typedef of the same file is resolved
(`typedef const char *foo; typedef foo *bar;` gives `char*` and `char**`). A function type or function-pointer typedef
makes no `TYPE_DECL`. A composite with a body and a name keeps its own `TYPE_DECL`, aliased to the first declarator's
name, and the typedef aliases it back (`typedef struct foo {..} abc;`); the same alias is written for
`struct point {..} origin;`. An anonymous one is a single `TYPE_DECL` named by the first declarator, with its members
and no typedef `TYPE_DECL`. Forward declarations (`struct fwd;`, `typedef struct foo foo;`) make a `TYPE_DECL`; a
variable of a struct type does not. Function-local typedefs, C++ `using X = T;` (file level, member, local) and a plain
`friend Bar;` are lowered too. The overlay `ALIAS_OF` pass (`passes/aliasof.go`) links each alias `TYPE_DECL` to the
`TYPE_DECL` it names, and `passes/external.go` adds external stubs for alias targets that are never declared (`int`,
`char*`, `_IO_FILE`). Spec and decisions: [c-typedef-typedecl-spec.md](c-typedef-typedecl-spec.md); measurements against
Joern: `evaluation/compare/results/types-2026-12-03.md`.

## Data flow

The passes for C are `buildCFG`, `linkC`, control dependence, reaching definitions and `globalEdges`; Python's class
and type recovery, dispatch, property and heap passes do not run. Joern's default-semantics operator flows apply
(an index or condition does not flow into the result; a cast's type is not a value); the built-in Python mutator
summaries are off, so a C function named `append` is an ordinary call; `--semantics` rules still apply.

- **CFG:** `for` (`continue` goes to the update), `do`/`while`, `switch` (jumps to every case, to the end without a
  `default`, falls through until `break`), `goto` to its label, `break`, `continue`, `return`.
- **References:** the nearest enclosing declaration: a `LOCAL` declared earlier in an enclosing block, a `for`
  initializer variable, a parameter, then a file-scope variable of the same file, then of any file. Shadowing works.
- **Definitions (Joern):** assignment, `++`/`--` and being an argument of a call define a variable; `&x` as an argument
  defines `x`. An access path is defined by a store into it, and a use sees the definitions of the variable, of the
  same path, of a containing path and of a path inside it unless it is only the base of a longer path (`killIndex`).
- **Access-path algebra (Joern's `AccessPath`):** `p->f`, `(*p).f` and `p[0].f` are one path; `&` and `*` cancel;
  `p[0]` is `*p`; a constant index matches only itself and a variable index may be any index.
- **Pointer aliases (Joern's `PointerAliasMap`):** a local or parameter that is only ever assigned the address of one
  variable (`p = &s`, `p = &s.f`, `p = (T *)&s`) shares its paths with that variable, in both directions
  (`p->a = x; use(s.a)`, `s.a = x; use(p->a)`). Also, unlike Joern, `*p` meets the whole of `s`.
  Flow-insensitive, intraprocedural, no pointer arithmetic.
- **Callee effects:** what a callee stores through a parameter (`buf[0] = ...`, `*p = ...`, `p->f = ...`) reaches the
  argument at the call site, including through `&x`, while no call context is open (Joern's output-argument rule).
- **Globals (not in Joern):** a write to a file-scope variable (assignment, `++`, a path store, a call argument the
  callee may write) in one function reaches the reads of the same variable, or a related path, in other functions
  through a context-free edge labeled like a heap edge. Variables of one name are one variable across files
  (`extern`); static linkage is not modeled.
- **Function pointers (not in Joern):** a call through a pointer reaches the functions whose address flows to it: a
  variable's assignments and initializers, values stored into a struct field of that name (including designated
  initializers) or into an array, and, for a parameter, the arguments at the calls that name its function. A pointer
  whose origin cannot be followed is any address-taken function with a matching argument count; more candidates than
  `--max-candidates` (default 8) leave the call unresolved. The report counts `indirect_calls_resolved` and
  `_unresolved`.
- **C library calls:** Joern's `DefaultSemantics` applies to every language and includes `cFlows`, 33 summaries of
  common libc calls (`strlen`, `atoi`, `free`, `strcmp`, `strncpy`, `fwrite`, `scanf`, ...). They are ported verbatim
  (`semantics/c.go`, checked against Joern v4.0.690 by `evaluation/compare`) and apply by function name after any
  `--semantics` rules; `--no-default-semantics` removes them. Only the listed flows propagate: Joern's `strncpy` carries
  its source to nothing, and `strcpy` or `memcpy` have no summary at all.
- **Other unresolved calls (macros you did not define, libc without a summary, anything else):** every argument is
  assumed to flow to its identifier and `&x` arguments and to the result, and a path through that assumption says so
  (`argument_flows`).

## Scan (`goern scan <dir> --language c`)

The catalog ports Joern's C queries (querydb `scanners.c`), keeping each query's logic and heuristics and returning
the node the Scala query returns. As in Joern, a rule runs when it carries the `default` tag, or when `--tags` names
one of its tags (`all` runs everything). A finding is `kind: "call"` (a node, no path) or `kind: "flow"` (a path).

| Rule | Joern query | Tags |
| --- | --- | --- |
| `c.call-to-gets`, `c.format-controlled-printf`, `c.call-to-scanf`, `c.call-to-strcat`, `c.call-to-strcpy`, `c.call-to-strtok`, `c.call-to-getwd` | `DangerousFunctions` | badfn, default |
| `c.getenv-to-strcpy` | ghidra `UserInputIntoDangerousFunctions` (tagged `badfn` only there) | badfn, default |
| `c.copy-loop` | `CopyLoops` | default |
| `c.setuid-without-setgid`, `c.setgid-without-setgroups` | `CredentialDrop` (dominance) | setxid, default |
| `c.file-operation-race` | `FileOpRace` | raceCondition, default |
| `c.malloc-memcpy-int-overflow` | `HeapBasedOverflow` (data flow) | integers, default |
| `c.strlen-truncation` | `IntegerTruncations` | integers, default |
| `c.constant-array-access-no-check` | `MissingLengthCheck` | default |
| `c.strncpy-no-null-term` | `NullTermination` (data flow) | strings, default |
| `c.unchecked-read-recv-malloc` | `RetvalChecks` | default |
| `c.signed-left-shift` | `SignedLeftShift` | integers, default |
| `c.socket-send` | `SocketApi` | default, posix |
| `c.free-field-no-reassign` | `UseAfterFree.freeFieldNoReassign` (data flow) | uaf, default |
| `c.free-returned-value`, `c.free-follows-value-reuse` | `UseAfterFree` (dominance, post-dominance) | uaf |
| `c.too-many-params`, `c.too-high-complexity`, `c.too-long`, `c.multiple-returns`, `c.too-many-loops`, `c.too-nested` | `Metrics` (4, 4, 1000, 1, 4, 3) | metrics |
| `c.input-to-system`, `c.input-to-format` | Goern additions, not in Joern | goern, default |

Where Joern asks a step Goern has no equivalent for, the port uses the nearest thing: Joern's stub methods (a `send`
with four parameters, `read`/`malloc` by name) become calls matched by name and argument count; `evalType` is the
declared type of an identifier, a literal or a cast; `dominatedBy` and `postDominatedBy` are computed from the CFG.
`c.input-to-*` take input from `getenv`, the buffer of `fgets`/`gets`/`fread`, `read`/`recv`/`recvfrom` and `main`'s
`argv`. SARIF lists only the rules of the language scanned. A candidate needs review, and a scan with no candidates is
not a safety verdict.

## C++

C++ files (`.cc .cxx .cpp .cp .ccm .cxxm .c++m .hpp .hh .hp .hxx .h++ .tcc`) are read with the C++ grammar by the same
frontend, preprocessor and passes; `--language c`, `cpp`, `c++` all select it. A `.h` header is ambiguous. c2cpg
decides from the files that include it; a file is lowered alone here, so the text decides: C++ when it uses C++
constructs (`namespace`, `template <`, `class X {`, `::`, access labels, `nullptr`, ...) and parses with no more syntax
errors than as C, or when it has errors as C and fewer as C++. A C function keeps its plain full name; nothing about C
changes.

Lowering follows c2cpg: `NAMESPACE_BLOCK`s (`namespace a::b` is two), `TYPE_DECL`s for classes, structs, unions and
enums with their data members as `MEMBER`s and their member functions as `METHOD` children, base classes as `TYPE_REF`
children tagged `base_class` (the list-valued `inheritsFromTypeFullName` has no storage here). A function's full name is
`scope.name:ret(types)` (`ns.A.get:int()`, `A.A:void(int)` for a constructor, `ns.A.operator=:A&(A&)`); template
arguments are stripped from scopes. Member functions that are not static carry the implicit `this` as parameter 0 of
type `Class*`, so call arguments and parameters line up: a method call `o.f(x)` or `p->f(x)` has the object as argument 0
and a `RECEIVER` edge to it, as in c2cpg. An unqualified call to a member of the enclosing class (or its bases, when
declared in the file) gets `this` the same way. Calls the frontend cannot bind keep c2cpg's
`<unresolvedNamespace>.f:<unresolvedSignature>(n)` full name.

Statements and expressions: `new T(a)` is `<operator>.new` around a block that allocates a temporary, calls the
constructor on it and yields it; `new int[n]` is `<operator>.new(<operator>.alloc(...))`; `delete`, `delete[]`
(`<operator>.deleteArray`); `static_cast<T>(x)` and friends are `<operator>.cast`; `throw` is a `THROW` control
structure, `try`/`catch` are `TRY` with `CATCH` children; a lambda is a method `<lambda>N` below the enclosing method plus
a `METHOD_REF`; range-based `for` is de-sugared as c2cpg does (`it = c.iterator(); T x; while (it.hasNext()) { x =
it.next(); body }`); `if (init; cond)`, `if (T x = v)` and `switch (init; v)` get a block holding the initializer and
the local; structured bindings assign a temporary and then its elements; `T x(a)` and `T x{a}` call `T`'s constructor
with `x` as receiver (`int x(5)` assigns); `T{a}` calls the constructor and `(T){a}` casts. Tree-sitter reads `P p(s);`
and `P q(f(a));` as function declarations (the most vexing parse); inside a function body a declaration whose
parameters are only names is lowered as the constructor call it almost always is.

Linking (without a type checker): a call resolves to the functions of its name, narrowed by argument count (default
arguments and variadics allowed), by whether it has a receiver (methods only), and by the receiver's declared class with
its bases and derived classes (virtual dispatch). A name shared by more than `--max-candidates` methods (`size`,
`get`, ...) leaves the call unresolved rather than link it to every class, as for function pointers; it is counted as
`CandidateCapHits` and the call keeps the unknown-call assumption. A call through a variable (a lambda, a function
pointer) resolves through the function-pointer analysis, which follows lambdas. A name that is no local, parameter or
global inside a member function and is a data member of the class (or a base) refers to the member. Data members are
shared by the member functions of their class like globals: a store to `this->v`, `o.v`, `p->v` or `v` in one function
reaches the reads of the member in other functions (heap edge `heap:Class::v`), and a local captured by a lambda is
shared with it. Pointer-query work is bounded per call site (20,000 expressions), and a query that runs out falls back
to the arity candidates.

Overloads of one arity are narrowed by the types the syntax shows (a literal, a variable with a declared type): the same plain type, two numeric types, pointers, a derived class for its base. Local classes are lowered below their function.

Not done for C++: overload resolution by the types of expressions (calls, fields), templates are not instantiated (a template is
analyzed once, with its type parameters as opaque types), operator overloads are not resolved (`a + b` stays
`<operator>.addition`), implicit conversions and constructors, default member initializers, copy elision and
destructor calls at scope exit, exceptions as flow edges from callees, namespace-qualified lookup (a qualified call
resolves by its last name), `using` directives, class members declared in another file when a function
is defined out of class (it is taken to be a class member unless the qualifier is a namespace of the same file), and
a `static` member defined out of class in a file that does not see the class gets a `this` parameter (arguments still
line up, since `this` is parameter 0).

## Differences from Joern

- Joern's C front end is CDT with a full type-resolving AST; Goern's is Tree-sitter plus its own preprocessor. Macro
  expansion is faithful to the standard but not to every GCC extension; columns after an expansion differ.
- Joern has no data-flow edges between functions through globals and does not resolve function-pointer calls; Goern does
  both (above). Joern's `PointerAliasMap` and access-path algebra are ported as described.
- Types, measured against Joern v4.0.690 (`evaluation/compare/results/types-2026-12-03.md`): on 25 small C cases the
  TYPE_DECLs agree on 23 and ALIAS_OF on 24; on 10 C++ cases all agree. Still different: `typedef` after an attribute,
  after `const` or after `[[..]]` is a Tree-sitter parse error here; Joern makes a TYPE_DECL per function
  definition (603 of 657 Joern-only TYPE_DECLs on the tree-sitter runtime); Joern lowers nested composites in C
  (`struct { .. } steps;` inside a struct is `Outer.steps`) and Goern only in C++; Joern writes an unresolved typedef
  target as `ANY` where Goern keeps the written name; Joern has a TYPE node, a TYPE -> TYPE_DECL `REF` edge and an
  EVAL_TYPE edge for far more nodes (936 TYPE nodes against 308 and 49,037 EVAL_TYPE edges against 9,075 on the
  runtime); `ALIAS_OF` ends at the `TYPE_DECL`, where Joern's ends at the `TYPE` node.
- Joern's longest-path choice per source and sink is replaced by the shortest representative (same reachability).
- Expression types are only those listed above; queries that need the type of a field access or call result do not
  match it.
- Not modeled: `setjmp`/`longjmp`, computed goto, inline assembly, static linkage, pointer
  arithmetic in alias tracking, aliases across functions beyond callee out-parameters.
- Joern's 33 C library summaries are ported (they were first recorded here, wrongly, as absent); a user `--semantics` file adds more.
