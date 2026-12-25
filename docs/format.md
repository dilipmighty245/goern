# Goern CPG binary format v1

All integers are little-endian. Fixed numeric schema IDs are defined in `cpg/schema`;
changing an existing numeric assignment is a file format change. Files contain no
serialized Go structs, pointers, native word sizes, compression or external references.

## Header: 80 bytes

| Offset | Width | Field |
| --- | --- | --- |
| 0 | 8 | ASCII `GOERNCPG` |
| 8 | 4 | Format version, currently 1 |
| 12 | 4 | Schema version, `0x00010001` for CPG 1.1 core vocabulary |
| 16 | 8 | Exact file size |
| 24 | 4 | Node count |
| 28 | 4 | Total edge count across all labels |
| 32 | 4 | Section count |
| 36 | 4 | Reserved flags, must be zero |
| 40 | 32 | SHA-256 of the entire file with these 32 bytes treated as zero |
| 72 | 8 | Reserved, must be zero |

SHA-256 detects corruption; it does not authenticate a file's producer.

## Section directory

The directory immediately follows the header. Each descriptor is 32 bytes:

| Offset in descriptor | Width | Field |
| --- | --- | --- |
| 0 | 2 | Section category |
| 2 | 2 | Owner node kind or edge kind; zero for global sections |
| 4 | 2 | Typed property ID; zero for non-property sections |
| 6 | 2 | Encoding |
| 8 | 8 | Element count |
| 16 | 8 | Absolute payload offset |
| 24 | 8 | Payload byte length |

Encodings are 1 = uint32, 2 = int32, 3 = byte, 4 = StringID, 5 = NodeID.
Payload length must equal count times element width. Descriptors are strictly ordered
by `(category, owner, property)` without duplicates. Payloads follow descriptor order;
each starts at the next eight-byte boundary after the previous section. Padding bytes
are zero. There are no trailing bytes or overlapping sections. Zero-length string data
is permitted; other mandatory arrays remain present even for an empty graph.

| Category | Contents | Encoding | Count |
| --- | --- | --- | --- |
| 1 | Node kind start boundaries | uint32 | `NodeKindCount+1` |
| 2 | String offsets | uint32 | Number of strings including empty + 1 |
| 3 | String bytes | byte | Total distinct string bytes |
| 4 | String property column | StringID | Owner kind's node count |
| 5 | Unsigned property column | uint32 | Owner kind's node count |
| 6 | Signed property column | int32 | Owner kind's node count |
| 7 | Byte/enum property column | byte | Owner kind's node count |
| 8 | Edge row offsets | uint32 | `NodeCount+1` |
| 9 | Edge targets | NodeID | Edge count for owner label |
| 10 | Optional edge string properties | StringID | Edge count for owner label |

Categories 1–3 are mandatory. Property columns are optional and default to zero when
absent. Every populated edge label requires categories 8 and 9 together. Category 10
is optional; missing values mean empty strings. Unknown versions, categories, encodings,
properties or owners are rejected rather than ignored.

## Indexing

Node IDs start at 1. Kind `kind` occupies `[starts[kind], starts[kind+1])`, with property
index `id-starts[kind]`. `starts[0]` is reserved and equals 1, `starts[1]` equals 1, and
the final boundary equals `NodeCount+1`. Empty partitions have repeated boundaries.

String zero is empty, so offsets begin `[0, 0, ...]`. Subsequent offsets strictly increase
and the final offset equals string-byte length. String `id` borrows
`data[offsets[id]:offsets[id+1]]`. The writer interns unique byte sequences globally;
loading checks offsets and references without allocating another uniqueness hash table.

CSR row `id` occupies `[offsets[id-1], offsets[id])`. Row offsets start at 0 and end
at the target count. Targets within each row are sorted ascending; equal targets sort
by string property ID when present. Parallel identical edges are preserved. Edge property
indexes correspond one-to-one with target indexes. IDs must refer to existing nodes and
strings; zero is accepted only for string properties.

## Mapping and ownership

Arrays align sufficiently for uint32 and int32 views. Mapped arrays and string bytes
are borrowed directly; the small kind-boundary table is copied into graph metadata.
Unsafe slice conversions are isolated in `cpg/internal/flat`, zero-copy string construction
in `cpg/intern`, and Windows OS mapping address conversion in its platform wrapper.

`Open` verifies the whole checksum and validates every referenced column before publishing
the graph. It therefore faults pages during loading even though it does not deserialize
or allocate the graph arrays. The file must remain immutable while mapped; publish new
versions with replacement rather than modifying or truncating an existing mapping.

Coordinate all readers before calling `Close`. Returned strings, neighbor cursors and
any lower-level borrowed views cannot be used after unmapping. `strings.Clone` creates
an owned copy when a string must outlive the graph. Close is idempotent. Concurrent reads
are supported; concurrent Close with reads is not supported.

## Semantic overlay extension

The Python semantic slice retains format v1 tags and section layout. It stores versioned
JSON provenance in the existing `META_DATA.VALUE` scalar as a Goern extension, with
`format: goern-overlays`, version 1, required pass names, semantic-rule digest, counts and
limitations. This is not CPG's list-valued OVERLAYS property. CALL FLAGS bits 1 and 2 mean
conservative unresolved return propagation and explicit input-to-return summary.

A REACHING_DEF edge whose string property starts with `heap:` (the remainder is the field
name) is a heap-write edge from a stored value to a read of that field in another method.
It is context-free: traversals that cross it discard their call context. Other
REACHING_DEF properties are variable names from the local reaching-definition solution.
The report carries `HeapFieldsLinked` and `HeapFieldsSkipped` counts.

`OverlayBuilder` replaces declared CSR labels and copies only modified property columns.
Derived replacement edges are deduplicated; original builder multigraph behavior is unchanged.
Interning new overlay strings lazily copies the base string arena to preserve StringIDs.
Commit requires exclusive ownership, consumes the base graph and transfers its mapping;
Abort/error leaves it readable. No reader/cursor/borrowed string can span that commit.
Saved enriched graphs use the same mmap validation path as base graphs.
