# Goern compared with Joern

Everything here is measured, by `evaluation/compare/compare.py`, against **Joern v4.0.690** (the macOS arm64 release,
SHA-256 `345342a64f95c975e19f91bbe49965e2b092f55e7024bbdeb419c72e61a2cf69`, run on OpenJDK 17.0.15 with
`-Xmx8g -XX:ActiveProcessorCount=4`) and the Goern in this repository, on one Apple M1 Pro (10 CPUs, 32 GiB, macOS 15.6),
in November 2026. The raw results are in `evaluation/compare/results/`. The comparison is not a claim of parity: Goern
is a rewrite of part of Joern, and the sections below say where it agrees, where it differs and why.

Reproduce (from the module directory; `JOERN_DIST` is the extracted `joern-cli`, and a `greadlink` shim is created
automatically on macOS):

```sh
CGO_ENABLED=1 go build -trimpath -o bin/goern ./cmd/goern
python3 evaluation/compare/compare.py run --goern bin/goern --joern-dist $JOERN_DIST --repeat 3 --output run.json
python3 evaluation/compare/compare.py table run.json
python3 evaluation/compare/compare.py differential --output diff.json
python3 evaluation/compare/compare.py differential-table diff.json
```

## What the measurements show

- **Speed and memory.** On the four corpora below Goern parses and runs its data-flow passes in 0.1 to 3.1 s using 24 to 161
  MiB; `joern-parse` (frontend plus default overlays) takes 4.7 to 11.9 s and 500 to 1,415 MiB. Joern has a fixed cost:
  a four-line C file takes 2.3 s and 290 MiB (three runs, 2.24 to 2.28 s). Net of it, the largest input, flatbuffers
  (102,000 lines), takes Joern about 9.6 s and 1.1 GiB against Goern's 3.1 s and 161 MiB, which is 3.1x in time and 7.0x in
  memory (3.8x and 8.8x before subtracting). On the small inputs the ratios are larger but mostly measure Joern's
  start-up. Goern's graph files are larger than Joern's (8 against 3 MiB for the C runtime, 42 against 9 MiB for
  flatbuffers) because Goern stores a flat, uncompressed, memory-mapped format while Joern writes compressed flatgraph.
- **Semantics on small programs.** On 107 programs (60 C, 22 C++, 25 Python) that differ only in the construct under test, Goern's verdict equals
  its test expectation on all 107, Joern's on 102, and the two agree on 102. Nine of the programs come from Joern's own c2cpg data-flow tests with Joern's verdicts; Joern passes all nine and Goern now does too (one, repeated `p = &s`, exposed a real gap that is fixed). In the five that differ, Joern reports no
  flow where one exists (a variable after a shadowing block, a store through a callee's pointer parameter, a lambda call,
  a `catch` handler, a comprehension whose iterable is the variable it binds). Apart from those nine the programs are Goern's own test tables, so this favours Goern; the query-level port of Joern's own data-flow tests follows.
- **Joern's own data-flow tests, query level (2026-11-25).** `evaluation/compare/port_joern_tests.py` transcribes the c2cpg and pysrc2cpg data-flow tests into `passes/testdata/joern-tests-full.json` (232 tests, 196 with an assertion that could be transcribed, 230 checks: 88 flow counts, 57 sets and 40 ordered lists of `(statement, line)` pairs, 26 selection sizes, 10 `reachableBy` counts, 9 non-empty). `passes/joerntests_test.go` evaluates each test's Scala query (`cpg.method.name("source").methodReturn`, `cpg.identifier`, `.argument(k)`, `.where(...)`, ...) over the Goern graph and compares. Goern reproduces **157 of 230 checks exactly** (112 of 140 C-side checks, 45 of 90 Python ones; the file prefix `c/` or `python/` is the language); 73 differ, each listed with its class and reason in `passes/testdata/joern-tests-deviations.json` (a listed check that starts to agree fails the test, so the table cannot go stale). By class: (b) documented deviation 17 (Joern keeps the longest path, Goern the shortest; Joern's flow counts; call code strings; dictionary and tuple lowering names), (c) missing feature 56 (no METHOD stubs for declared-only or undefined functions, which `cpg.method.name("sink").parameter` needs: 20 checks; Python module globals read in functions, class members, closures, type recovery of imported calls, undeclared names). The real binary (`run_joern_tests.py`, same Scala expressions, same `flowToResultPairs`) satisfies the test's own assertion on **219 of 230**; the other 11 are Python tests that need the fixture's own multi-file and type-recovery pipeline, which `joern-parse` does not reproduce in the replay (they are not a verdict on Joern). Per-check Joern-versus-Goern results: `evaluation/compare/results/joern-tests-2026-11-25.json`. Real Goern bugs found and fixed: a source or sink that is the target of an assignment found nothing, undeclared C variables carried no flow, and the code of `char *p = q;` was `*p = q` (Joern: `p = q`).
- **Library summaries were wrong, and are now checked.** Goern's C analysis had no summaries of C library calls, on the
  reading that Joern's default semantics are operators only. Joern v4.0.690's `DefaultSemantics` also contains
  `cFlows`, 33 summaries (`strlen`, `atoi`, `free`, `strncpy`, ...) applied to every language. This comparison found it;
  they are ported (`semantics/c.go`) and five of the programs below are checked against Joern's behavior.
- **Structure.** Counts of nodes differ in both directions and mostly for structural reasons, explained after the
  tables. Goern creates type declarations only for types with a body, which is a gap rather than a convention. The
  Python tables were re-measured on 2026-11-25 after comprehensions were lowered (`docs/gaps.md`, plan 17.25): 1,255
  unknown constructs on the dependency snapshot (1,473 before), of which 1,230 are import statements kept on purpose
  (the overlay counts 25 others); the C and C++ tables were not re-measured.

## Same small programs

Generated by `evaluation/compare/compare.py differential`. Each of the 107 programs has one `source()` call and one `sink(x)` call; the verdict is whether the tool reports a data flow between them. The programs are the data-flow tables of Goern's own tests (`passes/cases_test.go`, exported to `evaluation/compare/cases.json`); the `Expected` column is what the Goern test asserts.

| | Programs |
| --- | ---: |
| Goern verdict equals the expectation | 107 of 107 |
| Joern verdict equals the expectation | 102 of 107 |
| Goern and Joern agree | 102 of 107 |

| Program | Expected | Goern | Joern | |
| --- | :-: | :-: | :-: | --- |
| `c-control/assignment` | flow | flow | flow |  |
| `c-control/constant_is_not_tainted` | none | none | none |  |
| `c-control/overwritten` | none | none | none |  |
| `c-control/if_branch` | flow | flow | flow |  |
| `c-control/both_branches_overwrite` | none | none | none |  |
| `c-control/else_if_chain` | flow | flow | flow |  |
| `c-control/while_may_not_run` | flow | flow | flow |  |
| `c-control/while_sets_the_value` | flow | flow | flow |  |
| `c-control/for_loop_body` | flow | flow | flow |  |
| `c-control/for_may_not_run` | flow | flow | flow |  |
| `c-control/for_update_reads_the_value` | flow | flow | flow |  |
| `c-control/for_initializer_runs_first` | none | none | none |  |
| `c-control/do_runs_at_least_once` | none | none | none |  |
| `c-control/do_value_in_condition` | flow | flow | flow |  |
| `c-control/break_leaves_the_loop` | flow | flow | flow |  |
| `c-control/continue_goes_on` | flow | flow | flow |  |
| `c-control/switch_case` | flow | flow | flow |  |
| `c-control/switch_all_cases_overwrite` | none | none | none |  |
| `c-control/switch_without_default_may_skip` | flow | flow | flow |  |
| `c-control/switch_fallthrough` | flow | flow | flow |  |
| `c-control/switch_break_stops_fallthrough` | none | none | none |  |
| `c-control/goto_skips_the_overwrite` | flow | flow | flow |  |
| `c-control/goto_after_overwrite` | none | none | none |  |
| `c-control/early_return_leaves` | flow | flow | flow |  |
| `c-control/increment_reads_and_defines` | flow | flow | flow |  |
| `c-control/compound_assignment` | flow | flow | flow |  |
| `c-control/shadowed_variable` | none | none | none |  |
| `c-control/outer_variable_after_the_block` | flow | flow | none | **differ** |
| `c-control/ternary_takes_the_branches` | flow | flow | flow |  |
| `c-control/cast_keeps_the_value` | flow | flow | flow |  |
| `c-calls/return_value` | flow | flow | flow |  |
| `c-calls/return_value_ignored` | none | none | none |  |
| `c-calls/buffer_filled_by_the_callee` | flow | flow | flow |  |
| `c-calls/callee_leaves_the_buffer` | none | none | none |  |
| `c-calls/address_of_variable` | flow | flow | flow |  |
| `c-calls/address_of_with_constant` | none | none | none |  |
| `c-calls/struct_field` | flow | flow | flow |  |
| `c-calls/other_struct_field` | none | none | none |  |
| `c-calls/struct_value_field` | flow | flow | flow |  |
| `c-calls/whole_struct_sees_its_fields` | flow | flow | flow |  |
| `c-calls/array_element` | flow | flow | flow |  |
| `c-calls/other_array_element` | none | none | none |  |
| `c-calls/dereference` | flow | flow | flow |  |
| `c-calls/struct_passed_to_callee` | flow | flow | none | **differ** |
| `c-calls/unresolved_call_is_assumed_to_store` | flow | flow | flow |  |
| `c-calls/unresolved_call_result` | flow | flow | flow |  |
| `c-calls/library_atoi` | flow | flow | flow |  |
| `c-calls/library_strlen` | flow | flow | flow |  |
| `c-calls/library_strncpy_source_stays` | none | none | none |  |
| `c-calls/library_free_keeps_the_pointer` | flow | flow | flow |  |
| `c-calls/library_memcpy_is_assumed` | flow | flow | flow |  |
| `joern-own-tests/joern-tests/DataFlowTest28/find_source_in_caller` | flow | flow | flow |  |
| `joern-own-tests/joern-tests/DataFlowTest29/find_source_in_callee` | flow | flow | flow |  |
| `joern-own-tests/joern-tests/field_sensitivity_on_simplified_struct_members/flow_through_buf_only_not_len` | flow | flow | flow |  |
| `joern-own-tests/joern-tests/reassignment_drops_stale_pointer_alias/not_report_flow_after_pointer_reassignment` | none | none | none |  |
| `joern-own-tests/joern-tests/repeated_address_of_the_same_struct_keeps_the_alias/flow_when_every_assignment_takes_the_address_of_the_same_variable` | flow | flow | flow |  |
| `joern-own-tests/joern-tests/shadowed_pointer_alias_stays_on_the_inner_variable/flow_from_the_inner_pointer_write_to_the_struct_field` | flow | flow | flow |  |
| `joern-own-tests/joern-tests/outer_pointer_does_not_inherit_an_inner_alias/not_flow_from_the_outer_pointer_write_into_the_inner_alias_target` | none | none | none |  |
| `joern-own-tests/joern-tests/outer_pointer_read_does_not_use_an_inner_alias/not_flow_from_the_struct_write_into_the_outer_pointer_read` | none | none | none |  |
| `joern-own-tests/joern-tests/inner_pointer_write_does_not_reach_an_outer_pointer_read/not_flow_across_shadowed_pointer_names` | none | none | none |  |
| `cpp/local` | flow | flow | flow |  |
| `cpp/method_call_argument` | flow | flow | flow |  |
| `cpp/free_function_return` | flow | flow | flow |  |
| `cpp/overload_by_arity` | none | none | none |  |
| `cpp/overload_by_arity_flows` | flow | flow | flow |  |
| `cpp/default_argument` | flow | flow | flow |  |
| `cpp/field_through_methods` | flow | flow | flow |  |
| `cpp/field_constant` | none | none | none |  |
| `cpp/constructor_initializer` | flow | flow | flow |  |
| `cpp/new_expression` | flow | flow | flow |  |
| `cpp/lambda_capture` | flow | flow | flow |  |
| `cpp/lambda_parameter` | flow | flow | none | **differ** |
| `cpp/range_for` | flow | flow | flow |  |
| `cpp/try_catch` | flow | flow | none | **differ** |
| `cpp/if_initializer` | flow | flow | flow |  |
| `cpp/if_declaration` | flow | flow | flow |  |
| `cpp/structured_binding` | flow | flow | flow |  |
| `cpp/cast` | flow | flow | flow |  |
| `cpp/qualified_call` | flow | flow | flow |  |
| `cpp/static_member` | flow | flow | flow |  |
| `cpp/this_member` | flow | flow | flow |  |
| `cpp/virtual_dispatch` | flow | flow | flow |  |
| `python-comprehensions/list_element` | flow | flow | flow |  |
| `python-comprehensions/list_element_transformed` | flow | flow | flow |  |
| `python-comprehensions/element_is_a_constant` | none | none | none |  |
| `python-comprehensions/guard_does_not_block` | flow | flow | flow |  |
| `python-comprehensions/nested_generators` | flow | flow | flow |  |
| `python-comprehensions/set` | flow | flow | flow |  |
| `python-comprehensions/dictionary_value` | flow | flow | flow |  |
| `python-comprehensions/dictionary_from_pairs_of_constants` | none | none | none |  |
| `python-comprehensions/generator_in_a_call` | flow | flow | flow |  |
| `python-comprehensions/the_comprehension_variable_does_not_leak` | flow | flow | flow |  |
| `python-comprehensions/the_comprehension_variable_is_not_the_outer_one` | none | none | none |  |
| `python-comprehensions/the_iterable_sees_the_outer_variable` | flow | flow | none | **differ** |
| `python-comprehensions/outer_variable_in_the_element` | flow | flow | flow |  |
| `python-comprehensions/except_alias_is_a_local` | none | none | none |  |
| `python-output-arguments/stored_by_the_callee` | flow | flow | flow |  |
| `python-output-arguments/nested_output_arguments_are_not_expanded_as_in_joern` | none | none | none |  |
| `python-output-arguments/callee_that_stores_a_constant` | none | none | none |  |
| `python-output-arguments/callee_that_reassigns_the_parameter` | none | none | none |  |
| `python-output-arguments/callee_that_leaves_it_alone` | flow | flow | flow |  |
| `python-output-arguments/only_the_call_that_stored_it` | none | none | none |  |
| `python-output-arguments/the_call_that_stored_it` | flow | flow | flow |  |
| `python-output-arguments/stored_into_a_field_of_the_parameter` | flow | flow | flow |  |
| `python-output-arguments/stored_into_a_subscript_of_the_parameter` | flow | flow | flow |  |
| `python-output-arguments/constant_stored_into_a_field` | none | none | none |  |
| `python-output-arguments/returned_parameter_still_flows` | flow | flow | flow |  |

### Programs on which the tools differ

### `c-control/outer_variable_after_the_block` (Goern: flow, Joern: none)

```c
void f(void) {
    int x = source();
    {
        int x = 0;
    }
    sink(x);
}
```

### `c-calls/struct_passed_to_callee` (Goern: flow, Joern: none)

```c
struct s { int a; };
void put(struct s *p) {
    p->a = source();
}
void f(void) {
    struct s v;
    put(&v);
    sink(v.a);
}
```

### `cpp/lambda_parameter` (Goern: flow, Joern: none)

```cpp
void f() {
  auto g = [](int a) { sink(a); };
  g(source());
}
```

### `cpp/try_catch` (Goern: flow, Joern: none)

```cpp
void f() {
  int x = 0;
  try { x = source(); throw 1; } catch (int e) { sink(x); }
}
```

### `python-comprehensions/the_iterable_sees_the_outer_variable` (Goern: flow, Joern: none)

```python
def f():
    x = [source()]
    out = [x for x in x]
    sink(out)
```



## Java programs

`compare.py differential --languages java` (Joern v4.0.690, JDK 17, 2026-11-25; `evaluation/compare/results/differential-java-2026-11-25.json`
and `.md`) runs the 123 Java programs of `passes/javacases_test.go` (one `source()`, one `sink(x)`) through both tools. Goern gives the
expected verdict on 123 of 123 (the tests assert it); Joern on 111 of 123. The tools agree on 111 programs, and the 12 on which they differ
are all programs where Goern gives the expected verdict and Joern does not:

| Program | Expected | Goern | Joern | Documented cause (`docs/gaps.md`) |
| --- | --- | --- | --- | --- |
| `labeled_break_leaves_both_loops` | flow | flow | none | Joern jumps `break label` to the label, which precedes the loop |
| `switch_rule_does_not_fall_through` | none | none | flow | Joern lets an arrow `switch` rule fall through |
| `switch_rule_value` | flow | flow | none | the same lowering |
| `try_catch` | flow | flow | none | Joern does not reach a `catch` from a `throw` or a call of its `try` |
| `static_field_through_methods`, `initializer_of_a_field`, `two_objects_through_the_same_methods`, `super_constructor_stores_the_field`, `nested_class_reads_the_outer_field` | flow | flow | none | fields shared between the methods of a class are Goern heap edges that Joern does not have |
| `anonymous_class_captures`, `lambda_parameter` | flow | flow | none | captures and lambda calls through heap edges, which Joern does not have |
| `lambda_ignores_its_argument` | none | none | flow | Goern resolves `g.apply` to the lambda `a -> 0`, which ignores its argument; Joern probably treats `apply` as an unresolved library call whose arguments flow to its result (not checked) |

Joern's verdict is the output of its own `reachableByFlows`; "none" is not a claim that the program is safe. Goern does not follow
Joern's behaviour where Java defines another: see `docs/java-analysis.md`.

## JavaScript programs

`compare.py differential --languages javascript` (Joern v4.0.690 with jssrc2cpg, 2026-11-25;
`evaluation/compare/results/differential-javascript-2026-11-25.json` and `.md`) runs the 74 JavaScript programs of
`passes/jscases_test.go` (one `source()`, one `sink(x)`) through both tools. Goern gives the expected verdict on 74 of 74
(the tests assert it); Joern on 71 of 74. The tools agree on 71 programs, and the 3 on which they differ are all programs
where Goern gives the expected verdict and Joern does not:

| Program | Expected | Goern | Joern | Cause |
| --- | --- | --- | --- | --- |
| `labeled_break_leaves_both_loops` | flow | flow | none | Joern does not leave the outer loop at `break label` |
| `try_catch` | flow | flow | none | Joern does not reach a `catch` from a statement of its `try` |
| `module_variable` | flow | flow | none | a variable of the module shared by the functions that use it is a Goern heap edge, which Joern does not have |

Both tools miss a function value that is returned or passed as an argument (`closure_returns_a_captured_variable`,
`callback_argument`: the expectation is "none", the verdict of both). Joern's verdict is the output of its own `reachableByFlows`;
"none" is not a claim that the program is safe.

## Real code

The inputs are public: the tree-sitter C runtime (`go-tree-sitter` v0.25.0 `src`), Google flatbuffers v23.5.26
(`src`, `include`, `tests`, `grpc`), and the two PyGoat snapshots of `evaluation/pygoat`. Each tool ran three times
on each; the table gives the median. The data-flow rows run the same name-based queries in both tools.

Generated by `evaluation/compare/compare.py` (C and C++ tables: Apple M1 Pro, 10 CPUs, 32 GiB, macOS-15.6-arm64-arm-64bit; Python tables: see the provenance note below). Joern: `/private/tmp/goern-joern-v4.0.690/joern-cli` (JVM options `-Xmx8g -XX:ActiveProcessorCount=4`). Goern: `bin/goern`. Times are wall clock and the median of the repeated runs; memory is the peak sum of resident set sizes over the tool's process tree (Joern includes the JVM and the frontend process).

Each tool parses with its data-flow layer: `goern parse --with-dataflow` and `joern-parse` (frontend plus the default overlays).

**Measurement provenance.** The two C/C++ tables below (tree-sitter runtime, flatbuffers) were measured on the Apple M1
Pro named above and have **not** been re-measured since; they describe an earlier Goern build. The two Python tables
were re-measured on 2026-11-25 on an Apple M4 Pro (14 CPUs, 48 GiB, macOS 26.6.2) with the current Goern build, the
same Joern 4.0.690 (OpenJDK 17.0.18) and three runs each, with `evaluation/compare/compare.py run --only
python-pygoat-application python-pygoat-with-http --repeat 3`. That result file was written outside the repository
and is not stored in `evaluation/compare/results/`. Times and memory of the two machines must not be compared with
each other; the counts do not depend on the machine.

### c-tree-sitter-runtime (c): 43 files, 19,489 lines, 0.7 MB

| Metric | Goern | Joern |
| --- | ---: | ---: |
| parse + passes, seconds | 0.4 | 5.2 |
| peak memory, MiB | 46 | 527 |
| graph file, MiB | 8 | 3 |
| files | 44 | 45 |
| methods (internal) | 646 | 655 |
| type declarations | 13 | 754 |
| calls | 20,732 | 19,616 |
| operator calls | 18,183 | 16,923 |
| identifiers | 12,945 | 12,776 |
| locals | 1,632 | 2,285 |
| parameters | 1,209 | 2,440 |
| control structures | 2,399 | 1,783 |
| literals | 3,905 | 2,981 |
| unknown constructs | 0 | 35 |
| resolved calls | 1,971 | 1,793 |
| unresolved calls | 604 | 900 |
| reaching-definition edges | 101,287 | 167,155 |
| CFG edges | 44,205 | 48,584 |
| call edges | 2,342 | 19,458 |
| REF edges | 12,461 | 15,554 |
| CDG edges | 33,914 | 39,420 |
| nodes | 57,397 | 62,844 |
| edges | 407,206 | 589,158 |

Data flows (source call names, sink call names and argument position; a pair is a source line and a sink line):

| Source | Sink (arg) | Goern sources/sinks | Joern sources/sinks | Goern pairs | Joern pairs | Both | Only Goern | Only Joern |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `getenv|fgets|gets|recv|read|fread|fopen` | `system|popen|execl|execv|execvp|execlp` (1) | 0/0 | 0/0 | 0 | 0 | 0 | 0 | 0 |
| `getenv|fgets|gets|recv|read|fread|fopen` | `strcpy|strcat|memcpy|memmove|sprintf|snprintf` (2) | 0/92 | 0/72 | 0 | 0 | 0 | 0 | 0 |
| `malloc|calloc|realloc|ts_malloc|ts_calloc|ts_realloc` | `free|ts_free` (1) | 19/36 | 24/0 | 433 | 0 | 0 | 433 | 0 |
| `strlen|ts_subtree_total_bytes|ts_subtree_size` | `memcpy|memmove|memset|malloc|ts_malloc|ts_realloc` (3) | 29/37 | 26/18 | 282 | 11 | 1 | 281 | 10 |

Goern individual parse times (s): 0.4, 0.4, 0.3.
Joern individual parse times (s): 5.2, 5.2, 5.2.

### cpp-flatbuffers (cpp): 187 files, 101,842 lines, 4.0 MB

| Metric | Goern | Joern |
| --- | ---: | ---: |
| parse + passes, seconds | 3.1 | 11.9 |
| peak memory, MiB | 161 | 1,415 |
| graph file, MiB | 42 | 9 |
| files | 188 | 104 |
| methods (internal) | 7,908 | 3,301 |
| type declarations | 852 | 1,347 |
| calls | 93,119 | 68,409 |
| operator calls | 60,049 | 50,516 |
| identifiers | 83,317 | 46,814 |
| locals | 9,595 | 7,687 |
| parameters | 15,375 | 11,444 |
| control structures | 10,750 | 5,651 |
| literals | 34,048 | 17,212 |
| unknown constructs | 91 | 6 |
| resolved calls | 27,195 | 3,535 |
| unresolved calls | 5,957 | 14,358 |
| reaching-definition edges | 423,531 | 437,736 |
| CFG edges | 269,021 | 175,019 |
| call edges | 60,300 | 68,943 |
| REF edges | 73,950 | 55,893 |
| CDG edges | 123,957 | 116,255 |
| nodes | 324,961 | 235,848 |
| edges | 2,132,812 | 1,953,256 |

Data flows (source call names, sink call names and argument position; a pair is a source line and a sink line):

| Source | Sink (arg) | Goern sources/sinks | Joern sources/sinks | Goern pairs | Joern pairs | Both | Only Goern | Only Joern |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `getenv|fgets|gets|recv|read|fread|fopen|LoadFile` | `system|popen|execl|execv|execvp|execlp` (1) | 57/0 | 8/0 | 0 | 0 | 0 | 0 | 0 |
| `getenv|fgets|gets|recv|read|fread|LoadFile` | `strcpy|strcat|memcpy|memmove|sprintf|snprintf` (2) | 57/11 | 8/7 | 0 | 0 | 0 | 0 | 0 |
| `malloc|calloc|realloc|operator new|new` | `free|memcpy|memset` (1) | 0/17 | 0/13 | 0 | 0 | 0 | 0 | 0 |

Goern individual parse times (s): 3.1, 3.1, 3.1.
Joern individual parse times (s): 12.2, 11.9, 11.8.

### python-pygoat-application (python): 116 files, 8,119 lines, 0.3 MB

| Metric | Goern | Joern |
| --- | ---: | ---: |
| parse + passes, seconds | 0.1 | 3.0 |
| peak memory, MiB | 25 | 480 |
| graph file, MiB | 4 | 2 |
| files | 117 | 117 |
| methods (internal) | 574 | 875 |
| type declarations | 98 | 1,072 |
| calls | 7,818 | 14,702 |
| operator calls | 5,420 | 11,567 |
| identifiers | 4,642 | 11,564 |
| locals | 1,520 | 4,097 |
| parameters | 292 | 2,796 |
| control structures | 656 | 618 |
| literals | 5,167 | 6,289 |
| unknown constructs | 526 | 61 |
| resolved calls | 147 | 412 |
| unresolved calls | 2,251 | 2,723 |
| reaching-definition edges | 20,053 | 80,841 |
| CFG edges | 20,038 | 40,737 |
| call edges | 147 | 16,771 |
| REF edges | 4,478 | 15,719 |
| CDG edges | 18,196 | 13,567 |
| nodes | 25,791 | 61,496 |
| edges | 157,699 | 432,655 |

Goern individual parse times (s): 0.6, 0.1, 0.1.
Joern individual parse times (s): 4.7, 2.9, 3.0.

### python-pygoat-with-http (python): 172 files, 24,964 lines, 0.8 MB

| Metric | Goern | Joern |
| --- | ---: | ---: |
| parse + passes, seconds | 0.2 | 4.3 |
| peak memory, MiB | 41 | 836 |
| graph file, MiB | 9 | 5 |
| files | 173 | 173 |
| methods (internal) | 1,481 | 2,527 |
| type declarations | 241 | 3,010 |
| calls | 18,766 | 33,905 |
| operator calls | 13,395 | 26,457 |
| identifiers | 14,964 | 31,138 |
| locals | 3,617 | 10,616 |
| parameters | 1,887 | 11,845 |
| control structures | 2,788 | 2,309 |
| literals | 9,613 | 12,172 |
| unknown constructs | 1,255 | 229 |
| resolved calls | 945 | 2,013 |
| unresolved calls | 4,426 | 5,435 |
| reaching-definition edges | 56,346 | 219,707 |
| CFG edges | 53,465 | 98,047 |
| call edges | 969 | 56,192 |
| REF edges | 14,326 | 42,624 |
| CDG edges | 46,343 | 34,982 |
| nodes | 67,785 | 163,057 |
| edges | 416,731 | 1,114,367 |

Goern individual parse times (s): 0.2, 0.2, 0.2.
Joern individual parse times (s): 4.4, 4.2, 4.3.

### How to read the counts

- **Nodes and edges are not comparable one to one.** Joern adds a stub method and parameters for every external function a
  program calls (the parameter counts include those), a type declaration for every type it meets, `<clinit>` methods,
  and, for Python, the builtins and module methods; Goern creates nodes for what the source declares and records calls
  to anything else as unresolved. This is why Goern has fewer type declarations, parameters and call edges, and why
  Joern's Python graph is larger than Goern's.
- **Goern has more calls and control structures than Joern in C and C++** because its own preprocessor expands macros
  that Joern's frontend sees as opaque, and because it lowers C++ range-for and lambdas into more nodes.
- **Resolved and unresolved calls.** Goern resolves calls by name, narrowed by arity and, in C++, by receiver class;
  Joern resolves by the type information CDT computes. On flatbuffers Goern resolves 27,195 calls and leaves 5,957
  unresolved, Joern 3,535 and 14,358: CDT cannot bind most calls into headers it does not parse. Goern's figure counts
  calls linked to a candidate by name, up to the candidate cap; it does not mean they are all right.
- **Data flows.** The C and flatbuffers rows differ mainly because preprocessing differs (Goern expands `ts_free` as the
  header says; Joern sees the pointer call), so the same names are not the same calls in the two graphs. They are
  reported to show that name-based flow queries are sensitive to that, not as an accuracy measure. On the tree-sitter
  runtime the last row shows Goern finding many more pairs than Joern (282 against 11); the pairs Goern adds run through
  out-parameter and heap-field assumptions (`docs/c-analysis.md`) and include flows that do not occur at run time, so
  they are candidates, as everything Goern reports is.
- **Unknown constructs.** Goern's Python figures (526 and 1,255) are measured after comprehensions and `as` patterns
  were lowered (plan 17.25); for `python-pygoat-with-http` the Python overlay reports 25 unknown constructs apart from the import
  statements kept as `UNKNOWN` on purpose (1,255 - 25 = 1,230 imports). The edge count of `python-pygoat-with-http` is 416,731, of which 56,346 are reaching-definition edges, and
  the call counts are 945 resolved and 4,426 unresolved (plan 17.34).

## Limits of this comparison

- One machine, one Joern version, three runs; the times are medians and the runs agree to within 3%.
- Peak memory is the sum of resident set sizes of the tool's process tree sampled every 50 ms; it can miss a peak
  shorter than that, and for Joern includes the frontend child process and the JVM's committed heap.
- Joern's heap was capped at 8 GiB, not tuned; a smaller heap would lower its resident size and might raise its time.
- Goern is measured with its data-flow layer on (`--with-dataflow`), Joern with its default overlays. They compute
  different things (Goern has no type recovery pass for C; Joern has no heap/global edges).
- The flow queries are by name; they say nothing about the quality of Goern's or Joern's resolution of those names.
