// Package intern deduplicates strings without retaining Go string keys. An open
// addressed uint32 index points into a single byte arena and offset column.
package intern

import (
	"errors"
	"io"
	"math"
	"unsafe"

	"goern/cpg/internal/flat"
	"goern/cpg/schema"
)

var (
	ErrLimit  = errors.New("intern: uint32 string or byte limit exceeded")
	ErrFrozen = errors.New("intern: builder has been frozen")
)

type Builder struct {
	data    []byte
	offsets []uint32
	buckets []schema.StringID
	frozen  bool
}

// New reserves capacity for distinct nonempty strings and their total bytes.
// The empty string always exists as StringID(0).
func New(strings, bytes uint32) *Builder {
	return &Builder{
		data:    make([]byte, 0, int(bytes)),
		offsets: make([]uint32, 2, uint64(strings)+2),
	}
}

func hash(value string) uint64 {
	result := uint64(14695981039346656037)
	for i := 0; i < len(value); i++ {
		result ^= uint64(value[i])
		result *= 1099511628211
	}
	return result
}

func stringView(data []byte) string {
	return unsafe.String(unsafe.SliceData(data), len(data))
}

func (builder *Builder) grow() {
	size := max(16, len(builder.buckets)*2)
	buckets := make([]schema.StringID, size)
	for id := schema.StringID(1); int(id)+1 < len(builder.offsets); id++ {
		value := stringView(builder.data[builder.offsets[id]:builder.offsets[id+1]])
		index := hash(value) & uint64(size-1)
		for buckets[index] != 0 {
			index = (index + 1) & uint64(size-1)
		}
		buckets[index] = id
	}
	builder.buckets = buckets
}

// Intern copies only new byte sequences. Hash collisions are resolved with a
// complete byte comparison, including embedded NULs and non-UTF-8 input.
func (builder *Builder) Intern(value string) (schema.StringID, error) {
	if builder.frozen {
		return 0, ErrFrozen
	}
	if value == "" {
		return 0, nil
	}
	if len(builder.buckets) == 0 {
		builder.grow()
	}
	index := hash(value) & uint64(len(builder.buckets)-1)
	for id := builder.buckets[index]; id != 0; id = builder.buckets[index] {
		if stringView(builder.data[builder.offsets[id]:builder.offsets[id+1]]) == value {
			return id, nil
		}
		index = (index + 1) & uint64(len(builder.buckets)-1)
	}
	if uint64(len(builder.data))+uint64(len(value)) > math.MaxUint32 ||
		uint64(len(builder.offsets)) >= math.MaxUint32 {
		return 0, ErrLimit
	}
	if uint64(len(builder.offsets))*10 > uint64(len(builder.buckets))*7 {
		builder.grow()
		index = hash(value) & uint64(len(builder.buckets)-1)
		for builder.buckets[index] != 0 {
			index = (index + 1) & uint64(len(builder.buckets)-1)
		}
	}
	id := schema.StringID(len(builder.offsets) - 1)
	builder.data = append(builder.data, value...)
	builder.offsets = append(builder.offsets, uint32(len(builder.data)))
	builder.buckets[index] = id
	return id, nil
}

// Freeze transfers ownership of the arena to an immutable table and drops the
// ingestion index. The builder cannot be reused; no string bytes are copied.
func (builder *Builder) Freeze() (Table, error) {
	if builder.frozen {
		return Table{}, ErrFrozen
	}
	builder.frozen = true
	table := Table{data: builder.data, offsets: builder.offsets}
	builder.data, builder.offsets, builder.buckets = nil, nil, nil
	return table, nil
}

// Table is immutable. Views borrowed from a mapped file expire when it closes.
type Table struct {
	data    []byte
	offsets []uint32
}

// View validates and borrows existing buffers without copying. Callers must
// keep them alive and must not mutate them while the table is in use.
func View(data []byte, offsets []uint32) (Table, error) {
	if len(offsets) < 2 || uint64(len(offsets)) > math.MaxUint32 ||
		uint64(len(data)) > math.MaxUint32 || offsets[0] != 0 || offsets[1] != 0 ||
		offsets[len(offsets)-1] != uint32(len(data)) {
		return Table{}, errors.New("intern: invalid string table extent")
	}
	for i := 1; i < len(offsets); i++ {
		if offsets[i] < offsets[i-1] || uint64(offsets[i]) > uint64(len(data)) ||
			(i > 1 && offsets[i] == offsets[i-1]) {
			return Table{}, errors.New("intern: invalid string offset")
		}
	}
	return Table{data: data, offsets: offsets}, nil
}

func (table Table) Len() uint32 { return uint32(max(0, len(table.offsets)-1)) }

func (table Table) ByteLen() uint32 { return uint32(len(table.data)) }

// At returns a zero-copy string. Use strings.Clone to retain it after unmapping.
func (table Table) At(id schema.StringID) string {
	if uint64(id)+1 >= uint64(len(table.offsets)) {
		return ""
	}
	return stringView(table.data[table.offsets[id]:table.offsets[id+1]])
}

func (table Table) WriteOffsetsTo(writer io.Writer) (int64, error) {
	if !flat.LittleEndian() {
		return 0, errors.New("intern: persistence requires a little-endian host")
	}
	written, err := writer.Write(flat.Bytes(table.offsets))
	if err == nil && written != len(table.offsets)*4 {
		err = io.ErrShortWrite
	}
	return int64(written), err
}

func (table Table) WriteDataTo(writer io.Writer) (int64, error) {
	written, err := writer.Write(table.data)
	if err == nil && written != len(table.data) {
		err = io.ErrShortWrite
	}
	return int64(written), err
}
