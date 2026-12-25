# Implemented Python analysis slice

Implemented on 2026-11-24. This document describes actual behavior, while `plan.md`
retains the full five-milestone target. M2–M5 are not complete Joern replacements.

## Source ingestion and native lifetimes

`frontend` defines `AstCreator`, typed `DiffGraph` staging and a shared Go/Python worker
pipeline. Workers default to GOMAXPROCS. Stable sorted file ordinals, a bounded ordinal
window and byte reservations constrain out-of-order results; one coordinator merges all
nodes and interned strings deterministically. Tests block the first file while later
files finish and compare serial/parallel saved bytes. Oversized staging arrays are dropped.

Default source limits are 16 MiB/file and 128 MiB of in-flight reservations. Reservations
use `min(totalBudget, max(1 MiB, fileBytes*256+65536))`; this estimate also determines the
file's hard typed-staging allowance. It is not a hard process RSS limit. The growing global
graph, native CSTs, allocator retention and runtime memory are separate costs. Files that
outgrow their discovered size cannot consume extra source-read credits. Admission can
serialize large files, and a staging overrun fails instead of silently dropping nodes.

Python uses `go-tree-sitter` v0.25.0 and `tree-sitter-python` v0.25.0. `WithPython` owns
one parser and tree for one callback. Defers are scoped to that file, not the worker loop.
Lowering copies strings into owned staging; no CST pointers survive return. No query
cursor is created. Any future query cursor must close in the same scope.

This pinned binding retains a Go handle for non-nil parse options. The adapter uses nil
options, bounded input chunks, a 30-second native timeout capped by the context deadline,
and a pinned scalar cancellation flag. A joined watcher sets the flag on cancellation;
cleanup detaches the flag before unpinning/closing the parser. Tests cancel during native
parsing and check native ownership counters after success, syntax errors and cancellation.
Counters are lifecycle evidence, not native allocator/RSS measurements.

Python emits module/class scopes, methods/parameters/locals, imports and aliases, canonical
operators, calls, receiver/keyword slots, returns, f-strings and structured controls.
Syntax errors fail the file; unsupported expressions remain UNKNOWN with parser kind and
children. Unknown construct counts are persisted. Full Python binding, generator/async,
comprehension, pattern-matching and exception semantics are not complete.

## Immutable enrichment and persisted contracts

`graph.NewOverlay` replaces declared edge labels and copies modified property columns.
Node IDs and untouched arrays remain stable. `Intern` lazily copies/reindexes the existing
string arena once to preserve IDs before adding new strings. This transient copy must be
included in enrichment memory measurements. Successful commit consumes the input graph
and transfers its mmap ownership. Abort/failure leaves the input usable. No reader, cursor
or borrowed string may survive a commit on that input. This is exclusive ownership,
not a concurrent snapshot lease API.

Derived replacement edges are sorted and deduplicated; the base builder still preserves
multigraph duplicates. New nodes require preplanning or a full rebuild/remap. Format v1
tags and section layouts are unchanged.

`META_DATA.VALUE` holds a **Goern extension**, JSON with `format: goern-overlays`, version 1,
pass names, rule hash, counts and limitations. It is not CPG's list-valued OVERLAYS property.
Queries reject missing/unsupported required overlays. CALL FLAGS bits 1 and 2 indicate
unresolved conservative return propagation and an explicit return summary, respectively.
Re-enrichment clears/recomputes these bits; removing a summary restores body analysis.

## Passes and precision

`passes.Run` executes these barriers serially and publishes only after all succeed:

1. Flat AST parent, method owner, explicit membership and lexical indexes. REF links
   identifiers to declarations. The linker handles lexical functions, import aliases,
   relative package re-exports, `from . import module`, constructor receivers, single
   provable function return classes, `with ... as` bindings typed by `__enter__`'s return,
   aliases of those values, and self/cls method calls. A variable has a class only when all
   its provable definitions can be listed (at most 8 classes; the receiver is then a set and
   the call has one callee per class); definitions in mutually exclusive arms of one `if`
   statement with no enclosing loop are excluded structurally, and augmented, destructured,
   loop-target, cyclic, unprovable and async/generator-derived definitions are unknown.
   `for` targets are definitions.
   A bounded closed-world heap model (`passes/heap.go`) adds four kinds of class facts, each
   a class set. An instance field is typed by the union of the classes of every store to
   that field name, through any receiver; a store through an unknown receiver, or an
   augmented, with-as or destructuring write, poisons the name. A dict-container field
   (`{}`, `dict()`, `OrderedDict()` without arguments) has the union of its element-store
   classes when it is never aliased, escaped or mutated by an unmodeled method; reads
   through `x.f`, `x.f[k]`, `.get`, `.pop`, `.values()` and `.items()` loop targets are
   typed. A user-defined mapping container (`__getitem__` and `__setitem__` over an
   attribute, `passes/usercontainer.go`) is typed the same way, **only after `faithfulMapping`
   (`passes/faithful.go`) has checked the class's own code**: every base is a collection
   abstract class (`Mapping`, `MutableMapping`, ...; `dict` and unknown bases are rejected
   because `get` and `update` bypass the overrides); `__getitem__` and `__setitem__` work on
   exactly one attribute of self; that attribute is created empty by `__init__` (an empty
   literal or a call without arguments) and assigned nowhere else; the only elements any
   method stores into it are `__setitem__`'s value parameter and values read out of it;
   `__getitem__` returns only values read out of it, without a default; it is never aliased,
   returned or touched through another receiver, and may be handed only to analyzed
   functions that provably only read the parameter (checked recursively, four calls deep,
   for every candidate callee). The residual assumption is that a no-argument call that
   creates the container (`self.ContainerCls()`) creates an empty one. The model also needs
   the instances to be provably only built into attributes that are subscripted, read
   through the dict API or iterated. A
   parameter has the union of the classes passed at every analyzed call site, solved as a
   least fixpoint when parameters feed one another through call cycles (the result is
   accepted only if a strict recomputation reproduces it; a cycle with no caller outside
   it stays unknown); a call that
   may reach the method without being resolved to it, an unpacked argument that may supply
   the parameter, decorated definitions, escaping methods and variadic parameters give
   unknown (a method escapes when its name is used as a value; an identifier that resolves
   to a parameter or local variable of the same name is not such a use). `goern explain-params
   <source>` reports, per unknown parameter, which of these reasons applied and at which call. Method lookup follows analyzed base classes in declaration order, so an
   inherited method resolves; a base that is not exactly one analyzed class stops the lookup
   unresolved when it could define the method. Inheritance otherwise serves relatedness.
   Not modeled: list/set/tuple contents, class-level attributes, reflection/setattr and
   callers outside the analyzed sources. It is not a full fixed-point type/points-to engine.

   The candidate cap. A class set larger than the cap is unknown, so a call has at most
   that many CALL edges. The cap is `passes.Options.MaxCandidates` (`goern parse
   --max-candidates N`): zero means 8, the largest value is 64, and the overlay metadata
   records the cap (`MaxCandidates`), how many unions it dropped (`CandidateCapHits`), the
   size of the largest (`LargestDroppedUnion`) and how many `self` calls had more overriding
   methods than the cap (`SelfCallOverflows`). A `self.m()` call runs the enclosing class's
   method or any override in an analyzed subclass; with more overrides than the cap it stays
   unresolved instead of resolving to the one method of the enclosing class.

   Member-path definitions (`passes/reaching.go`; Joern's CallCode definitions and
   `UsageAnalyzer.isContainer`/`isPart`/`sameVariable`). An attribute or subscript path
   rooted at a local variable or parameter (`data['k']`, `self.items`, `a.b['k']`) is defined
   by an assignment to it (`data['k'] = v`, also augmented) and by a call that has it among
   its arguments (`self.items.append(x)` through the mutator summaries, an unresolved
   call's assumption, or a resolved callee's out-parameter). A use sees the definitions of
   the variable, of the same path, of a path that contains it, and, unless the use is only the
   base of a longer path (the `data` of `data['other']`), of a path inside it, so
   `data['k'] = v; sink(data)` flows and `data['k'] = v; sink(data['other'])` does not. A store
   to the same path replaces the earlier definitions; binding the variable again drops its
   attribute paths but not its subscripts, as Joern's `killIndex` does. The value stored
   flows into the path expression, and an out-parameter reads the variable's members like the
   variable. A field-based heap edge between a store and a read of the same path of a
   parameter that is never reassigned, in one method, is dropped: the reaching definitions
   are exact there. Aliases (`x = a; x.b = v`) are not tracked, as in Joern.

   Operator flows (`operatorResults`). A call without semantics lets every argument flow
   to its result; Joern's DefaultSemantics narrows two operators that Goern emits:
   `indexAccess (1, -1)` (the container, not the key) and `conditional (2, -1), (3, -1)`
   (the branches, not the condition). The frontend lowers `a if c else b` to
   `<operator>.conditional(c, a, b)` as Joern does.

   Flow-sensitive receivers (`passes/reach.go`). The CFG is built before the linker so that
   the resolver can use it. For a use of a local variable that has several definitions, all in
   the use's own method, `reachingDefinitions` walks the CFG backwards from the use: a
   definition that certainly replaces the earlier ones ends a path, any other is recorded and
   the path goes on, and only the definitions found type the use. Where the CFG is not trusted
   the answer stays flow-insensitive: a use in a `finally` clause (return, break and continue
   do not pass through it in the CFG), a variable that a nested function writes
   (`nonlocal`/`global`), a use that is not in the CFG, and any path that reaches the method
   entry without a definition (which in a valid program means an edge is missing). A
   definition does not kill when it sits in a `with` (the manager may swallow the exception), a
   `match` (alternatives are laid out in sequence), an operand that a short circuit
   (`and`, `or`, a conditional expression) may skip, or any unknown construct. The structural
   if-arm rule remains as the second choice. `global` and `nonlocal` names no longer create a
   local in the function that declares them, so a write binds the enclosing variable.

   List fields (`passes/heap.go`, `emptyList`, `listReaders`). A field whose every store is an
   empty list (`[]` or `list()`) is a list container, typed like a dict container: the element
   classes are the union of the instance classes stored with `append(x)`, `insert(i, x)` or
   `field[i] = x`, through the class, its relatives and receivers of unknown class (which
   join the union rather than being ignored). Elements are read by `for x in field` (one
   target), `field[i]`, `field.pop()` and `field.pop(i)`. The container must never be aliased,
   passed on, returned, extended (`extend`, `+=`), assigned a slice or used by any other
   unmodeled operation, every stored value must be an instance, and a field that is a dict
   in one store and a list in another is unknown. Iterating a dict still yields keys, never
   typed. Slices, `enumerate`, set and tuple contents, non-empty list literals and
   list-valued local variables are not modeled and stay unresolved.

   Heap-write flow (`passes/fieldflow.go`) links a plain `obj.f = value` store to reads of
   the same field name in other methods with a REACHING_DEF edge from the stored value to
   the read, whose property is `heap:<field>` (`passes.IsHeapEdge`). The model is
   field-based and instance-insensitive: every instance of a class shares the field, so it
   over-approximates. A store links only when its receiver class is provable; a read links
   when its class is provable and related (equal, ancestor or descendant over analyzed
   bases) to the store class, or, for a read of unknown class, when all provable store
   owners of that field form one related family. Augmented and destructuring stores,
   stores through unknown receivers, property setters, `setattr`, `__dict__` and `__slots__`
   are not linked. A field whose read-by-store product exceeds 16,384 pairs is skipped
   and counted (`HeapFieldsSkipped`). A taint traversal that crosses a heap edge drops its
   call context and may then bind to every caller at the next parameter, so heap edges are
   context-free. Unknown calls remain unresolved instead of choosing
   arbitrary same-name global functions.

   Call-argument definitions and out-parameters (`passes/reaching.go`, `frontend/python`,
   `query/taint`; from Joern's `ReachingDefProblem.definitionsOf`, `DdgGenerator`,
   `MethodDecoratorPass` and `TaskCreator.tasksForUnresolvedOutArgs`). A call of a function
   or method defines each of its identifier arguments that resolves to a local variable or
   parameter (receivers included): the definition is the argument node, it kills the earlier
   definitions of that variable, and the earlier value still reaches it through the
   argument's own read. For an **unresolved** call every argument (except a field name) also
   gets a REACHING_DEF edge to each identifier argument it is not (Joern's assumption;
   `--no-argument-assumption` / `passes.Options.NoArgumentAssumption` drops it, keeping
   summaries, out-parameters and the argument to result flow). A **resolved** call adds no such edge and no argument-to-result
   edge: its callee is summarized instead. The frontend gives every `METHOD_PARAMETER_IN` a
   `METHOD_PARAMETER_OUT` (same name, index, variadic flag; AST child of the method;
   `PARAMETER_LINK` from the in-parameter). The CFG places the out-parameters between the body
   and the exit (a `return` continues at the first one). An out-parameter receives the
   in-parameter, the definitions of the parameter that reach it, and the value of every store
   into a member or subscript of the parameter (`p.f = v`, `p[k] = v`; Joern's `isContainer`).
   In a backward search an identifier argument of a resolved call continues, with the call
   site pushed, in the out-parameter of the callee parameter it binds, but only while no call
   context is open, exactly as Joern does; a store made by a callee of the callee is not
   followed. Divergences from Joern: variables are declaration-resolved, not name-matched;
   operators, calls with a flow summary and call-expression arguments define nothing; a
   resolved call has no argument-to-argument edge (Joern's EdgeValidator rejects it too: an argument of a call to an internal method without semantics is not a valid source of an edge to a sibling argument, `isValidEdgeToExpression`).
   The edges of the assumption carry the REACHING_DEF property `assumed` (`passes.AssumedEdge`).
   The search orders its states by (assumed hops, path length), a Dijkstra-style order that is
   the plain breadth-first one when no assumed edge is involved, so a path with fewer assumed
   hops is returned before a shorter one that needs more; paths come out in that order.
   `taint.Options.NestedOutputArguments` (`-nested-outputs` in the harness, off by default) also
   follows what a callee stores into an argument inside an open call context, with the call
   sites matched; Joern does so only while no context is open (`tasksForUnresolvedOutArgs`).
   `taint.Path.ArgumentFlows` lists the calls whose assumed hop a path crosses, because such a
   hop is an assumption and not a flow of the value. Graphs saved before
   out-parameters existed have none and are queried without this expansion.

   Built-in mutator summaries (`semantics.Defaults`, matched by unqualified name): `append`,
   `appendleft`, `extend`, `extendleft`, `add`, `update` send every explicit argument to the
   receiver; `insert` and `__setitem__` send their value (argument 2); `setdefault` sends
   argument 2 to the receiver and, with the receiver, to the result. They apply only to a
   method call that resolves to no analyzed code, so the receiver is not known to be a
   builtin container: the call keeps its `UnknownCall` flag (still reported as an uncertain
   call) and gains `NameModeledCall`. A resolved method of the same name is analyzed instead,
   a loaded rule takes precedence, and `--no-default-semantics` removes the set. A hop
   through a summarized call is a modeled flow and is not listed in `ArgumentFlows`. Joern
   ships no such Python summaries (its default treats these calls as unresolved externals),
   so this is a deliberate precision refinement, reported in the overlay metadata
   (`default_semantics_sha256`, `argument_assumption`).

   Properties (`passes/property.go`). A class defines a property as one getter decorated
   exactly `@property`, `@cached_property` or `@functools.cached_property`, optionally one
   `@name.setter` and any number of `@name.deleter`s (which only delete and are ignored). Any
   other decorator, an undecorated or repeated definition of the name, or a setter without a
   getter in the same class leaves that class unmodeled. A read `obj.name` gets a
   `heap:<name>` REACHING_DEF edge from the expression of every `return` in the getter
   (`PropertyReadsLinked`), and a store `obj.name = value` through a property with a setter
   gets one from `value` to the setter's value parameter (`PropertyStoresLinked`), so the
   value flows through the setter's body and the getter; the field-based heap edge between
   such a store and the reads, which would bypass the body, is dropped for every class related
   to a setter class. A typed receiver links the classes related to its class (bases and
   subclasses) and is skipped when any of them is unmodeled; an untyped receiver links only
   when every analyzed definition of the name is a modeled property and they form one family
   (a guess from the name). A plain property cannot be assigned, so a store that could reach
   one makes the name unmodeled; a cached property is overridden by a store like a field, so
   the getter value and the stored value both reach the reads. Descriptors, `getattr`, a
   property on a class reached through an unknown base and other decorators stay unlinked.

2. Structured CFG construction for sequencing, assignments, expressions, short circuits,
   returns, branches, loops/break/continue and conservative try/handler edges. Finally
   on abrupt exits, context-manager effects, yield/async scheduling and infeasible branch
   predicates are incomplete. No implicit control taint is added.
3. Cooper-Harvey-Kennedy post-dominators on reversed CFGs and derived CDG. Nodes with no
   exit-reaching path have no post-dominator result. A 50-graph independent set oracle
   checks the algorithm, including loops and irreducible control flow.
4. Flow-sensitive local reaching definitions using declaration identities, bitset unions,
   GEN/KILL and a fixed-size work queue. RHS evaluation precedes assignment generation.
   Default method scratch is 64 MiB, estimated before allocating dense rows. An oversized
   method aborts the overlay; sparse/block-level fallback is still pending. A total derived
   edge budget defaults to 20 million. Heap writes, alias-sensitive containers and global/
   nonlocal mutation are incomplete. Field reads and tuple/container expressions are
   conservative unions.

Known call returns go through the callee's return and actual/formal bindings. They do not
automatically inherit every argument. Unknown external returns conservatively inherit
arguments/receiver and are marked as uncertain on paths. Such a summary is not evidence
that dependency code was traversed. All successful runs still have partial language and
precision coverage; an exhausted traversal budget is separately reported as truncated.

## Semantic rules

`--semantics rules.json` or `rules.yaml` supports version 1 flow summaries:

```yaml
version: 1
functions:
  - name: decode
    flows: [{from: 1, to: -1}]
  - name: trusted_constant
    flows: []
```

Input 0 is the receiver; inputs 1..256 are positional arguments; `-2` as an input means every
explicit argument, positional and keyword (the receiver excluded). An output is the return
value `-1` or a position 0..256, so `{from: 1, to: 0}` says that the first argument is stored
into the receiver (Joern's `(from, to)` mappings); a target is written only when it is an
identifier of a local variable or parameter. Named call arguments remain ARGUMENT_INDEX=-1 and bind formals
by ARGUMENT_NAME during analyzed calls. Summary selection currently addresses positional
slots, not keyword names. First matching rule wins; `regex: true` enables Go regexes. Qualified method names
and unqualified names are supported. Empty flows suppress return taint in all categories;
they do not make body-side sinks safe or establish a category-specific sanitizer.

Rules are capped at 1 MiB, 1024 functions and 256 mappings/function; unknown fields,
invalid regexes, duplicate function selectors, unsupported versions/mappings, multiple
documents and YAML anchors/aliases are rejected. YAML depth/node limits also apply.
Canonical JSON is SHA-256 hashed into overlay provenance. No custom summaries were used
in the saved PyGoat comparison.

## Queries and scans

`query.New(store).Method().NameRegex(".*Handler").Call().NameExact("exec").Argument(1)`
is a lazy fixed-depth value cursor. Its hot exact-filter traversal tests and benchmarks
allocate zero bytes. Regex compilation, index setup, taint searches and JSON output allocate.
Check cursor errors and keep the graph open until iteration ends.

`taint.ReachableByFlows` follows incoming RD edges and matched actual/formal/return
transitions. Visitation keys include node and interned call context. Queries seeded inside
a callee with no calling context may enumerate its resolved callers. This is open-context
existential reachability, not one particular application invocation.

Methods on a call-graph cycle (direct or mutual recursion) form a recursion group
(`query/taint/recursion.go`). A call between two methods of one group does not push a
call context, and a parameter reached inside the group is bound by every call of the group
as well as by the entry call of the current context. Counting recursive hops in the
context multiplied the states with every recursive call site (exponentially, up to the
call-depth limit) without adding information. This treatment is context-insensitive inside
the group: it can add paths, never remove one. `taint.Options.Recursion` (`goern query flows
--recursion groups|self|none`) selects the treatment: `groups` (default) collapses every
recursion group, `self` only methods that call themselves directly, `none` keeps every call
context apart up to the call-depth limit. On the PyGoat dependency graph only `groups` is
viable: `urlopen` and its `NTLMConnectionPool` override form a mutual group of two, and with
`self` or `none` all five dependency probes truncate on the state budget and lose their paths;
the 13 application pairs, the negatives and the `control_requests_*` cases are identical in
every mode, and no mode produced a path that another rejected. `taint.Options.Profile` fills a `Profile`
(states, distinct nodes, call contexts, heap-edge states, states by call depth, hottest
methods and nodes) to analyze a truncated search; `evaluation/pygoat/goern -profile` prints it.

Defaults: 100,000 states, 256 backward steps, call depth 8, 200 representative paths and
128 MiB scratch reservation. State/depth/call/path exhaustion returns `truncated` plus
reasons. Excess scratch reservation returns an error. The reservation estimates graph
indexes, relation staging and state tables; it is not an OS-enforced RSS limit. Context
checks cover traversals/index copying; graph opening/checksum validation and sorting are
not preemptible. A shortest representative is retained per source/sink/context rather
than every possible path. Returned paths contain detached IDs; no graph lease is retained.

Paths separately report intermediate assignments, multiple application methods, dependency
source prefixes and uncertain external calls/UNKNOWN constructs. Supply dependency prefixes
explicitly; manifest dependency presence alone cannot establish a taint path.

`scan.Run` has a small HTTP/input() source catalog and seven candidate rule families.
It covers SQL text, shell-enabled subprocesses, eval/exec/compile, explicit pickle.loads,
unsafe explicit yaml.load, explicit Requests/httpx URLs and open() paths. Alias matching
for these sink catalog rules is incomplete even where import call linking works. This is
not Joern querydb parity or an exhaustive Python vulnerability scanner. JSON/SARIF reports
expose coverage, overlay limitations and truncation. Zero candidates is not a safety verdict.

Remaining work includes C/C++, native release linking on Linux/Windows, the general pass
scheduler, full type recovery, global/nonlocal effects, typing of parameters whose callers include unresolved same-named calls (the chain now reaches
HTTPConnectionPool.urlopen, but reads of `request.url` on parameters of unknown class do not
link to the heap stores) and urllib3 linking, sparse data flow, RPC, comprehensive rules and medium/million-line scale gates.
