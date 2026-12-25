# Phase 2 spec: C/C++ typedef names as TypeDecls, and ALIAS_OF for C/C++

Status: **implemented and verified 2026-12-03** (see "Outcome" at the end). Written before implementation. Companion to `docs/remaining-phases-plan.md` (Phase 2) and
`docs/type-edges-plan.md`. Line numbers are deliberately not cited: re-read the live files.

## What Joern does (ground truth)

Source: `c2cpg` `AstForTypesCreator.astForDeclarator`, `astsForCompositeType`, `astsForElaboratedType`,
`astsForEnum`; expectations in c2cpg's `DeclSpecifierTests`, `TypeNodePassTests`, `EnumTypeTests`,
`ClassTypeTests`, `AstCreationPassTests`, `StructTypeTests`. The real Joern binary was not available in this
session (the v4.0.690 distribution under `/private/tmp` is gone), so behaviour below is read from the Scala
sources and test expectations, not measured.

| Input | TYPE_DECL nodes | `aliasTypeFullName` |
| --- | --- | --- |
| `typedef int mytype;` | `mytype` | `int` |
| `typedef const char * foo; typedef foo * bar;` | `foo`, `bar` | `char*`, `char**` (qualifiers dropped, typedef chain resolved) |
| `typedef struct foo {..} abc;` | `foo`, `abc` | `foo` -> `abc`, `abc` -> `foo` (both directions) |
| `typedef enum color {..} C;` | `color`, `C` | `color` -> `C`, `C` -> `color` (both directions) |
| `typedef struct { int m; } t;` | one: `t`, with the members | none |
| `typedef struct foo foo_t;` | `foo_t` (no struct decl, a declarator exists) | `foo` |
| `struct foo;` (no declarator) | `foo` (no body) | none |
| class member `typedef int plain_t;` (C++) | `S.plain_t` | `int` |

Joern's `AliasLinkerPass` links `TYPE_DECL -[ALIAS_OF]-> TYPE` by `aliasTypeFullName`.

## Goern today

- `frontend/c` creates a TypeDecl only for a struct, union, enum or class **with a body and a name**. Typedef
  names get no node, and an anonymous `typedef struct {..} T;` is dropped together with its members.
- `schema.AliasTypeFullName` exists but nothing sets it.
- `passes/aliasof.go` (Phase 1) links TypeDecl -> TypeDecl through `alias_of` TypeRef children (Go, JS/TS). This
  is already a deliberate deviation from Joern's TYPE_DECL -> TYPE target; Phase 2 keeps TypeDecl -> TypeDecl so
  all languages stay consistent. Recorded as a deviation, not fixed here.

## Design

### Frontend (`frontend/c/declarations.go`)

1. A `type_definition` gets its own lowering (`typedef`), replacing the specifier-only path:
   - one TypeDecl per declarator: `Name` = declared name, `FullName` = qualified like other C++ TypeDecls,
     `ParserTypeName` = `type_definition`, `Code` = the whole declaration, `AliasTypeFullName` = the cleaned
     aliased type;
   - cleaned type = the specifier text with `const`/`volatile` dropped (they are sibling nodes in tree-sitter),
     `struct`/`union`/`enum` keyword dropped, whitespace collapsed, one `*` per pointer declarator, and a
     base name that is an earlier typedef of the same file replaced by that typedef's alias (so `foo *` becomes
     `char**`). C++ names go through `stripTemplateTags` and `joinName(scopeParts(..))`;
   - declarators that are not a plain name or a pointer chain (arrays, function pointers, references) still
     get a TypeDecl but **no alias** (deviation: Joern writes `int[4]`, `int(*)(int)`).
2. A typedef whose specifier is a composite with a body and a name: the composite keeps its TypeDecl and gets
   `AliasTypeFullName` = the first declarator's name when that declarator is a bare name and differs from the
   composite's full name (Joern also sets it for a pointer declarator, which would assert the wrong thing).
3. A typedef whose specifier is an anonymous composite with a body, and whose first declarator is a bare name:
   the composite TypeDecl takes the declarator's name, has no alias, and that declarator does **not** produce a
   second TypeDecl. If the first declarator is not a bare name the anonymous composite stays dropped.
4. C++ class members: `member()` lowers `type_definition` with the same function, parent = the class.

### Passes

- `passes/aliasof.go`: also run for `languageC` (covers C and C++); besides `alias_of` TypeRef children, read
  `AliasTypeFullName` of non-external TypeDecls. When several TypeDecls share a full name, the resolution map
  prefers one without an alias (so `typedef struct foo foo;` links to the struct, not to itself).
- `passes/external.go`: non-external TypeDecls' `AliasTypeFullName` joins the TypeRef full names that need an
  external stub (so `int`, `char*`, `_IO_FILE` resolve as targets, as in Joern).

## Out of scope (stay open in `docs/gaps.md`)

- `struct foo;` forward declarations without a declarator, and `struct foo` used as a variable's type.
- Typedefs inside function bodies (the statement lowering still ignores `type_definition`).
- Cross-file typedef chains (a file is lowered in isolation), arrays/function pointers/references as alias text.
- C++ `using X = Y;` (`alias_declaration`) and friend declarations, which Joern also turns into aliases.
- Linking TypeDecl -> TYPE instead of TypeDecl -> TypeDecl.
- Resolving a typedef name to its target in the C++ method linker (`passes/ccpp.go`); the new alias TypeDecls
  have no members, so they must not change existing resolution. Verified by the existing C++ tests.

## Tests

Frontend (`frontend/c`, cgo): every row of the table above that is in scope, plus the declarator forms with no
alias, a duplicated typedef name, and a C++ member typedef. Passes (`passes/aliasof_test.go`,
`passes/external_test.go`): the property path, the prefer-non-alias rule, stub creation for alias targets, an
end-to-end C parse through `Run`.

## Outcome (2026-12-03)

Implemented as designed: `frontend/c/typedefs.go` (new), small edits in `frontend/c/declarations.go` and
`frontend/c/creator.go`, `passes/aliasof.go`, `passes/external.go`. Tests: `frontend/c/typedef_test.go`,
`passes/aliasof_test.go` (the old `TestAliasOfLanguageGateC`, which asserted C emits nothing, became
`TestAliasOfLanguageGatePython` plus four C tests), `passes/external_test.go`, `passes/ctypedef_test.go`.
`gofmt -l .`, `go build ./...`, `go vet ./...`, `go test ./...`, `go test -race` on `frontend/c` and `passes`, and
`CGO_ENABLED=0 go vet/test` are clean. On the 43-file tree-sitter runtime (`go-tree-sitter` module cache, `src/`),
a base parse is byte-identical across two runs, and the overlay finds 27 typedef TYPE_DECLs, 26 with an alias, 26
ALIAS_OF edges.

Findings that changed the spec while implementing:

- Tree-sitter does not parse `typedef` as a `type_definition` when it follows an attribute, `const` or `[[..]]`: it
  yields an ERROR node with `typedef` read as a type name. c2cpg's `DeclSpecifierTests` cover these forms; they are
  open (the three cases were dropped from the frontend tests).
- The real Joern binary was not available, so every Joern behaviour here comes from reading c2cpg's Scala and its
  tests. Phase 3 must confirm them against the binary (notably `unsigned` vs `unsigned int`, the duplicate TYPE_DECL
  for `typedef struct foo foo;`, and anonymous typedef'd structs).

## Phase 3 corrections (2026-12-03)

Joern v4.0.690 was fetched and run (`evaluation/compare/compare_types.py`, results in
`evaluation/compare/results/types-2026-12-03.md`). It overturned several decisions above, which were read from the
Scala sources; the code now follows the binary:

- `typedef unsigned x;` is `unsigned int`; builtin names are canonical, `volatile` is kept (c2cpg `BasicTypeNames`).
- Arrays get an alias (`int[4]`, dimensions in source order); a pointer-to-array or array-of-pointers gets none.
- A function type or function-pointer typedef makes **no** TYPE_DECL (the spec said "TYPE_DECL without alias").
- An anonymous composite makes no typedef TYPE_DECL at all, even for later declarators (`T, *PT` is one TYPE_DECL),
  and is named after the first declarator even when that is a pointer.
- A named composite is aliased to the first declarator's name whatever it declares, including a pointer
  (`typedef struct foo {..} *foo_p;`) and a variable (`struct point {..} origin;`).
- Forward declarations get a TYPE_DECL (`struct fwd;`, and `typedef struct foo foo;` yields the elaborated
  specifier's TYPE_DECL as well as the typedef's); function-local typedefs, `using X = T;` and `friend Bar;` do too.
  These were "out of scope" above and are implemented.
- Still open: `typedef` after an attribute (Tree-sitter), nested composites in C, `ANY` for unresolved targets, and
  Joern's TYPE_DECL per function, which is wider than typedefs.
