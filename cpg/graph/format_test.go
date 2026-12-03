package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"goern/cpg/schema"
)

func fixtureBytes(tester testing.TB) []byte {
	tester.Helper()
	graph, _ := fixture(tester)
	path := filepath.Join(tester.TempDir(), "fixture.cpg")
	require(tester, graph.Save(path))
	data, err := os.ReadFile(path)
	require(tester, err)
	return data
}

func repairChecksum(data []byte) {
	clear(data[checksumStart:checksumEnd])
	checksum := sha256.Sum256(data)
	copy(data[checksumStart:checksumEnd], checksum[:])
}

func descriptorFor(tester testing.TB, data []byte, category uint16) []byte {
	tester.Helper()
	count := int(binary.LittleEndian.Uint32(data[32:]))
	for i := 0; i < count; i++ {
		descriptor := data[headerSize+i*descriptorSize : headerSize+(i+1)*descriptorSize]
		if binary.LittleEndian.Uint16(descriptor) == category {
			return descriptor
		}
	}
	tester.Fatalf("missing section %d", category)
	return nil
}

func payloadFor(tester testing.TB, data []byte, category uint16) []byte {
	tester.Helper()
	descriptor := descriptorFor(tester, data, category)
	start := binary.LittleEndian.Uint64(descriptor[16:])
	length := binary.LittleEndian.Uint64(descriptor[24:])
	return data[start : start+length]
}

func TestOpenBorrowsMappedColumns(tester *testing.T) {
	graph, _ := fixture(tester)
	path := filepath.Join(tester.TempDir(), "mapped.cpg")
	require(tester, graph.Save(path))
	mapped, err := Open(path)
	require(tester, err)
	defer mapped.Close()
	base := uintptr(unsafe.Pointer(unsafe.SliceData(mapped.mapped)))
	limit := base + uintptr(len(mapped.mapped))
	pointers := []uintptr{
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.parts[schema.Call].strings[schema.Name]))),
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.parts[schema.Call].uints[schema.LineNumber]))),
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.parts[schema.Call].ints[schema.ArgumentIndex]))),
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.parts[schema.Call].bytes[schema.Flags]))),
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.edges[schema.AST].offsets))),
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.edges[schema.AST].targets))),
		uintptr(unsafe.Pointer(unsafe.SliceData(mapped.edges[schema.ReachingDef].properties))),
		uintptr(unsafe.Pointer(unsafe.StringData(mapped.String(3, schema.Name)))),
	}
	for _, pointer := range pointers {
		if pointer < base || pointer >= limit {
			tester.Fatal("column was deserialized instead of mapped")
		}
	}
	for i := 0; i < 32; i++ {
		other, err := Open(path)
		require(tester, err)
		require(tester, other.Close())
	}
}

func TestCanonicalPersistenceAndReplacement(tester *testing.T) {
	graph, _ := fixture(tester)
	directory := tester.TempDir()
	first := filepath.Join(directory, "first.cpg")
	second := filepath.Join(directory, "second.cpg")
	require(tester, graph.Save(first))
	require(tester, graph.Save(second))
	original, err := os.ReadFile(first)
	require(tester, err)
	copyBytes, err := os.ReadFile(second)
	require(tester, err)
	if !bytes.Equal(original, copyBytes) {
		tester.Fatal("same graph serialized differently")
	}
	require(tester, graph.Save(first))
	mapped, err := Open(first)
	require(tester, err)
	defer mapped.Close()
	resaved := filepath.Join(directory, "mapped-copy.cpg")
	require(tester, mapped.Save(resaved))
	copyBytes, err = os.ReadFile(resaved)
	require(tester, err)
	if !bytes.Equal(original, copyBytes) {
		tester.Fatal("mapped graph did not reserialize canonically")
	}
	blocked := filepath.Join(directory, "directory.cpg")
	require(tester, os.Mkdir(blocked, 0700))
	if err := graph.Save(blocked); err == nil {
		tester.Fatal("expected failed directory replacement")
	}
	leftovers, err := filepath.Glob(filepath.Join(directory, ".goern-*.tmp"))
	require(tester, err)
	if len(leftovers) != 0 {
		tester.Fatalf("temporary files leaked: %v", leftovers)
	}
	var uninitialized Graph
	if !errors.Is(uninitialized.Save(first), ErrFormat) {
		tester.Fatal("uninitialized graph was saved")
	}
}

func TestRejectCorruptFiles(tester *testing.T) {
	valid := fixtureBytes(tester)
	mutations := []struct {
		name   string
		mutate func([]byte)
	}{
		{"magic", func(data []byte) { data[0] ^= 0xff }},
		{"version", func(data []byte) { binary.LittleEndian.PutUint32(data[8:], 999) }},
		{"schema", func(data []byte) { binary.LittleEndian.PutUint32(data[12:], 999) }},
		{"file-size", func(data []byte) { binary.LittleEndian.PutUint64(data[16:], math.MaxUint64) }},
		{"node-limit", func(data []byte) { binary.LittleEndian.PutUint32(data[24:], math.MaxUint32) }},
		{"edge-count", func(data []byte) { binary.LittleEndian.PutUint32(data[28:], 999) }},
		{"section-count", func(data []byte) { binary.LittleEndian.PutUint32(data[32:], math.MaxUint32) }},
		{"no-sections", func(data []byte) { binary.LittleEndian.PutUint32(data[32:], 0) }},
		{"flags", func(data []byte) { data[36] = 1 }},
		{"reserved", func(data []byte) { data[72] = 1 }},
		{"section-overflow", func(data []byte) {
			binary.LittleEndian.PutUint64(descriptorFor(tester, data, sectionStarts)[16:], math.MaxUint64)
		}},
		{"section-overlap", func(data []byte) {
			binary.LittleEndian.PutUint64(descriptorFor(tester, data, sectionOffsets)[16:], headerSize)
		}},
		{"length-overflow", func(data []byte) {
			binary.LittleEndian.PutUint64(descriptorFor(tester, data, sectionStarts)[24:], math.MaxUint64)
		}},
		{"count-overflow", func(data []byte) {
			binary.LittleEndian.PutUint64(descriptorFor(tester, data, sectionStarts)[8:], math.MaxUint64)
		}},
		{"encoding", func(data []byte) {
			binary.LittleEndian.PutUint16(descriptorFor(tester, data, sectionStarts)[6:], encodingByte)
		}},
		{"node-owner", func(data []byte) {
			binary.LittleEndian.PutUint16(descriptorFor(tester, data, sectionString)[2:], 65535)
		}},
		{"property", func(data []byte) {
			binary.LittleEndian.PutUint16(descriptorFor(tester, data, sectionString)[4:], 65535)
		}},
		{"edge-owner", func(data []byte) {
			binary.LittleEndian.PutUint16(descriptorFor(tester, data, sectionTargets)[2:], 65535)
		}},
		{"category", func(data []byte) {
			binary.LittleEndian.PutUint16(descriptorFor(tester, data, sectionEdgeProp), 65535)
		}},
		{"partition-start", func(data []byte) { payloadFor(tester, data, sectionStarts)[0] = 0 }},
		{"partition-order", func(data []byte) {
			binary.LittleEndian.PutUint32(payloadFor(tester, data, sectionStarts)[8:], 999)
		}},
		{"string-offset", func(data []byte) { payloadFor(tester, data, sectionOffsets)[0] = 1 }},
		{"string-end", func(data []byte) {
			payload := payloadFor(tester, data, sectionOffsets)
			binary.LittleEndian.PutUint32(payload[len(payload)-4:], math.MaxUint32)
		}},
		{"string-reference", func(data []byte) {
			binary.LittleEndian.PutUint32(payloadFor(tester, data, sectionString), math.MaxUint32)
		}},
		{"csr-first-offset", func(data []byte) { payloadFor(tester, data, sectionEdgeRows)[0] = 1 }},
		{"csr-offset", func(data []byte) {
			binary.LittleEndian.PutUint32(payloadFor(tester, data, sectionEdgeRows)[4:], math.MaxUint32)
		}},
		{"csr-zero-target", func(data []byte) {
			binary.LittleEndian.PutUint32(payloadFor(tester, data, sectionTargets), 0)
		}},
		{"csr-target", func(data []byte) {
			binary.LittleEndian.PutUint32(payloadFor(tester, data, sectionTargets), math.MaxUint32)
		}},
		{"csr-order", func(data []byte) {
			payload := payloadFor(tester, data, sectionTargets)
			binary.LittleEndian.PutUint32(payload, 5)
			binary.LittleEndian.PutUint32(payload[4:], 1)
		}},
		{"edge-property", func(data []byte) {
			binary.LittleEndian.PutUint32(payloadFor(tester, data, sectionEdgeProp), math.MaxUint32)
		}},
	}
	for _, mutation := range mutations {
		tester.Run(mutation.name, func(tester *testing.T) {
			data := bytes.Clone(valid)
			mutation.mutate(data)
			repairChecksum(data)
			if _, err := decode(data); !errors.Is(err, ErrFormat) {
				tester.Fatalf("corruption accepted: %v", err)
			}
		})
	}
	for length := 0; length < len(valid); length++ {
		if _, err := decode(valid[:length]); !errors.Is(err, ErrFormat) {
			tester.Fatalf("accepted truncation at %d", length)
		}
	}
	corrupt := bytes.Clone(valid)
	corrupt[len(corrupt)-1] ^= 1
	path := filepath.Join(tester.TempDir(), "corrupt.cpg")
	require(tester, os.WriteFile(path, corrupt, 0600))
	if _, err := Open(path); !errors.Is(err, ErrFormat) {
		tester.Fatalf("checksum failure accepted: %v", err)
	}
	if _, err := Open(path + ".missing"); !errors.Is(err, os.ErrNotExist) {
		tester.Fatalf("missing file error lost: %v", err)
	}
}

func FuzzDecode(fuzzer *testing.F) {
	fuzzer.Add(fixtureBytes(fuzzer))
	fuzzer.Add([]byte(fileMagic))
	fuzzer.Fuzz(func(tester *testing.T, input []byte) {
		if len(input) > 1<<20 {
			tester.Skip()
		}
		data := bytes.Clone(input)
		if len(data) >= headerSize {
			repairChecksum(data)
		}
		graph, err := decode(data)
		if err != nil || graph.NodeCount() > 10000 {
			return
		}
		for id := schema.NodeID(1); uint32(id) <= graph.NodeCount(); id++ {
			_ = graph.String(id, schema.Name)
			for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
				cursor := graph.Out(id, kind)
				for cursor.Next() {
					if cursor.Node() == 0 || uint32(cursor.Node()) > graph.NodeCount() {
						tester.Fatal("invalid validated endpoint")
					}
				}
			}
		}
	})
}
