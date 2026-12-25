# Java analysis (stage 1: base graph, stage 2: passes)

`goern parse <dir> --language java -o java.cpg` reads `.java` files with `tree-sitter-java` v0.23.5 (CGo builds only) into a
javasrc2cpg-shaped base graph (language `JAVASRC`). Stage 2 (below) adds the semantic passes behind `--with-dataflow`.

Shapes follow Joern's javasrc2cpg: a NAMESPACE_BLOCK per package, TYPE_DECLs (`pkg.Outer$Inner`) with base types as
`inherits_from` TypeRef children, MEMBERs, METHODs `pkg.Class.m:ret(types)` with `this` as parameter 0, `<init>` and
`<clinit>`, field initializers lowered into constructors, receivers as argument 0 with a RECEIVER edge, javasrc2cpg's
operator names, `new` as an alloc block, lambdas as `<lambda>N` plus METHOD_REF, enhanced `for` lowered both ways
(array and iterator), switch, try/catch/finally, records, enums, anonymous classes. Imports are UNKNOWN nodes, as in
the Python frontend. Unsupported syntax stays UNKNOWN with its parser type; caps follow c2cpg (1,000 initializers).

Measured: 317 public files (flatbuffers and protoc-gen-validate Java, 2.4 MB) parse in 0.34 s into 160,374 nodes; the only
UNKNOWNs are imports.

Frontend limits: no symbol solver (types resolve through the file's imports, its own types and java.lang; other names keep
their declared text), no binding tables. Not Joern parity.

## Annotations

Annotations are lowered as javasrc2cpg does (checked against Joern v4.0.690), in `frontend/java/annotations.go`. They sit under the
annotated TYPE_DECL, METHOD (constructors and interface methods too), MEMBER (one per declarator) and METHOD_PARAMETER_IN (variadic
and record components included). Lambda parameters, `this` and METHOD_PARAMETER_OUT carry none. A type's annotations come before its
modifiers in AST order.

```
ANNOTATION                       NAME (last segment), FULL_NAME, CODE as JavaParser prints it: @A({ "a", "b" }, n = 1)
  ANNOTATION_PARAMETER_ASSIGN    one per argument, ORDER in written order; CODE `name = value`, or `value` when unnamed
    ANNOTATION_PARAMETER         CODE the parameter name, `value` when unnamed
    ANNOTATION_LITERAL           ARGUMENT_INDEX 2; NAME and CODE the literal without quotes
    ARRAY_INITIALIZER            ARGUMENT_INDEX 2; children are ANNOTATION_LITERAL / ANNOTATION numbered 1..
    ANNOTATION                   a nested annotation value, ARGUMENT_INDEX 2
```

Every edge is AST. FULL_NAME is resolved through the imports, the file's own types (nested ones as `Outer$Nest`) and java.lang, as for
every other type of the frontend. A value that is not a literal, an array or an annotation (a constant, `Foo.class`, `1 + 2`) has no
node; its text stays in the CODE of the ASSIGN and of the ANNOTATION. The output is identical for any formatting of the source
(comments, line breaks, spacing) and is cut at the 1000-character CODE cap.

Differences from Joern: when the name cannot be resolved Joern writes `ANY` as FULL_NAME, Goern keeps the written name; the CODE of
exotic value expressions (calls, casts) is the whitespace-collapsed source, not a full JavaParser pretty-print; a text block loses its
opening line but keeps its indentation. The ASSIGN, PARAMETER and ARRAY_INITIALIZER nodes have no position, as in Joern.

Matching a parameter by annotation, for a spec: walk `METHOD -AST-> METHOD_PARAMETER_IN -AST-> ANNOTATION` and compare the ANNOTATION's
FULL_NAME (or NAME for the simple name). A value is `ANNOTATION -AST-> ANNOTATION_PARAMETER_ASSIGN -AST->` its ANNOTATION_PARAMETER
(the key) and its ANNOTATION_LITERAL, ARRAY_INITIALIZER or ANNOTATION (the value). The same two steps from TYPE_DECL, METHOD and MEMBER
give class, method and field annotations. Nothing in `report/` or `passes/` reads these nodes yet.

## Stage 2: passes

```sh
goern parse src --language java --with-dataflow -o java.cpg
goern query flows java.cpg --source-name source --sink-name sink
goern scan src --language java --format sarif
```

Layer `java_dataflow`, linker pass `java-linker` (`passes/java.go`, CFG in `passes/javacfg.go`), `capabilities` lists `java` under
`analysis_languages`. The passes are the ones the C, Python and Go frontends use: CFG, REF, CALL, CDG, reaching definitions, then the
taint search. The reference is Joern's `javasrc2cpg` and `dataflowengineoss`.

What the linker does:

- **Identifiers (REF)** refer to the nearest enclosing declaration: a local declared earlier in an enclosing block or in a `for`
  header, a parameter, what a lambda or an anonymous class sees where it is written, then a field of the class or of one of its
  analyzed bases.
- **Calls** refer to the method of the full name the frontend gave. A call on an object also reaches the methods that override it in
  analyzed subclasses. A call whose method the frontend could not name is resolved by name, argument count, the declared class of its
  receiver and the `inherits_from` hierarchy, then narrowed by the declared types of the parameters (boxing, widening and subclassing
  are accepted, an unknown type is compatible). A call through a variable holding a lambda reaches the lambda. A name shared by
  more than `--max-candidates` methods stays unresolved.
- **Library calls**: Joern's default Java summaries (`String.split`, `PrintStream.println`, ...) apply by full name;
  `--no-default-semantics` removes them. Where the frontend cannot solve a signature (`<unresolvedSignature>`), the call takes the
  full name of the one summary with the same class, method name, argument count and known argument types.
- **Unresolved calls** assume every argument flows to its identifier arguments (the receiver included) and to the result, as Joern
  does; a path through such a hop reports it. `--no-argument-assumption` turns this off.
- **Definitions** follow Joern: a variable is defined by assignment and by being an argument of a call; an access path (`this.f`,
  `a.f`, `a[i]`) is defined by a store into it.
- **Fields** are shared by the methods of a class and its subclasses (a static field by every method) through context-free heap
  edges, whichever instance holds the value; a local captured by a lambda or an anonymous class is shared with it. This is more
  than Joern does and is instance-insensitive.
- **Exceptions**: a `catch` handler is reached from every call and `throw` of its `try` body, and `finally` runs after the
  handlers. Joern does not model the first of these (checked against v4.0.690); an exception that leaves a callee is not followed.

Deviations that follow Java rather than Joern (checked against Joern v4.0.690): `break label` leaves the labelled statement (Joern
jumps to the label, which precedes the loop), an arrow `switch` rule does not fall through, and a `catch` is reached from its `try`.
The `this` parameter has AST order 1 (Joern: 0); queries here use the parameter index.

Scan: the Java bundle follows Joern's querydb (`scan/java.go`): `java.call-to-exec`, `java.sql-injection`, `java.xss-servlet`,
`java.ineffective-certificate-check`, `java.unsafe-crypto-hash-algo`, `java.low-pbe-key-iterations`. Joern's `call-to-exec` query
matches a method name against a full name and finds nothing; the Goern rule flags the calls it means.

Tests: `passes/javacases_test.go` (flow programs, also exported to `evaluation/compare/cases.json` for the differential run),
`passes/javalink_test.go` (linking), `passes/java_test.go`.

Lombok loggers: a class annotated `@Slf4j`, `@XSlf4j`, `@Log4j2`, `@Log4j`, `@CommonsLog`, `@Log`, `@JBossLog` or `@Flogger` (simple name or
`lombok.extern.*` qualified) gets a `private static final` MEMBER `log` typed `org.slf4j.Logger`, `org.slf4j.ext.XLogger`,
`org.apache.logging.log4j.Logger`, `org.apache.log4j.Logger`, `org.apache.commons.logging.Log`, `java.util.logging.Logger`,
`org.jboss.logging.Logger` or `com.google.common.flogger.FluentLogger`. Calls on `log` then have the full name a declared `Logger` field
gives (`org.slf4j.Logger.info:<unresolvedSignature>(1)`). An explicit field `log` is kept as is; the field name from `lombok.config` is
not read. A nested class without the annotation still finds the enclosing class's `log` (the generated field is a real static field);
a separate top-level class does not. Other Lombok output (`@Getter`, `@Setter`, `@Data`, `@Builder`, constructors) is not generated.

Not modeled: reflection, generics (types are erased), overload resolution beyond the declared types the frontend records, access to
the fields of the enclosing object from an inner class (found by name only), interface default and static initialization order,
`finally` after an abrupt exit, streams and library callbacks, typed external METHOD stubs (stubs have `ANY`-typed parameters). See `docs/gaps.md`. A query
that finds 0 paths is never a safe verdict, and an unresolved call is not one either.

## Pattern matching, imports and call repair (2026-12-25)

- **Record patterns and type patterns.** `x instanceof T v`, `x instanceof R(c1, c2)` and the patterns of `case` labels lower
  as javasrc2cpg does: `logicalAnd(instanceOf checks, { binding = ((T) x)[.component()]; ...; true })`. A nested record is
  matched through a `$objN` temporary; `var` takes the component type the record declares (type variables erased); `_`
  binds nothing. A pattern `case` is `IF(match) { IF(guard) { statements } }` with the bindings as LOCALs at the start of
  the entry; a selector that is not a name is evaluated once, as the switch condition, into a temporary. A record declared
  in another file gets the check and the LOCALs but no accessor assignments, and a qualified record name (`Outer.Rec(..)`)
  is not parsed as a record pattern by the grammar in use.
- **Imports.** `import pkg.*;` of a JDK package resolves through `frontend/java/jdkclasses.txt`, the exported public classes
  of the JDK (names only, generated by `frontend/java/tools/GenJdkIndex.java`). Precedence: a type declared in the file,
  a single-type import, a class of the same directory, a static-imported member class, then the on-demand imports; a name
  two wildcards provide stays unresolved. `java.lang` is covered by a curated list. Wildcards of other packages stay
  unresolved. An unknown name after a single static import (or one static wildcard) is a static field access.
- **Calls.** An unqualified call that matches several same-arity overloads takes their declared return type when they agree.
  After linking, a call linked to exactly one method of the receiver's own class takes that method's signature and return
  type (not for inherited methods, constructors, or a return of `java.lang.Object`).
- **Cross-file type names.** Before the stubs are made, a bare class name that the per-file frontend could not qualify
  takes the full name of the one top-level class of that name in the same directory (`passes/qualify.go`).
- **External stubs** carry a signature, parameters `p0..pn` of type `ANY`, an empty block and a `METHOD_RETURN`.
