package graph

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"goern/cpg/intern"
	"goern/cpg/internal/flat"
	"goern/cpg/schema"
)

var ErrFormat = errors.New("graph: invalid or unsupported CPG file")

const (
	fileMagic       = "GOERNCPG"
	formatVersion   = 1
	schemaVersion   = 0x00010001
	headerSize      = 80
	descriptorSize  = 32
	checksumStart   = 40
	checksumEnd     = 72
	sectionStarts   = 1
	sectionOffsets  = 2
	sectionStrings  = 3
	sectionString   = 4
	sectionUint     = 5
	sectionInt      = 6
	sectionByte     = 7
	sectionEdgeRows = 8
	sectionTargets  = 9
	sectionEdgeProp = 10
	encodingUint    = 1
	encodingInt     = 2
	encodingByte    = 3
	encodingString  = 4
	encodingNode    = 5
	maxSections     = 3 + int(schema.NodeKindCount-1)*(int(schema.StringPropertyCount-1)+
		int(schema.UintPropertyCount-1)+int(schema.IntPropertyCount-1)+int(schema.BytePropertyCount-1)) +
		3*int(schema.EdgeKindCount-1)
)

type diskSection struct {
	category uint16
	owner    uint16
	property uint16
	encoding uint16
	count    uint64
	offset   uint64
	length   uint64
	data     []byte
}

func align(value uint64) uint64 { return (value + 7) &^ 7 }

func (graph *Graph) sections() []diskSection {
	sections := []diskSection{
		{category: sectionStarts, encoding: encodingUint, count: uint64(len(graph.starts)),
			data: flat.Bytes(graph.starts[:])},
		{category: sectionOffsets, encoding: encodingUint, count: uint64(graph.strings.Len()) + 1},
		{category: sectionStrings, encoding: encodingByte, count: uint64(graph.strings.ByteLen())},
	}
	for category := uint16(sectionString); category <= sectionByte; category++ {
		for kind := schema.NodeKind(1); kind < schema.NodeKindCount; kind++ {
			part := &graph.parts[kind]
			appendColumn := func(property int, encoding uint16, data []byte, count int) {
				if count > 0 {
					sections = append(sections, diskSection{category: category, owner: uint16(kind),
						property: uint16(property), encoding: encoding, count: uint64(count), data: data})
				}
			}
			switch category {
			case sectionString:
				for property, column := range part.strings {
					appendColumn(property, encodingString, flat.Bytes(column), len(column))
				}
			case sectionUint:
				for property, column := range part.uints {
					appendColumn(property, encodingUint, flat.Bytes(column), len(column))
				}
			case sectionInt:
				for property, column := range part.ints {
					appendColumn(property, encodingInt, flat.Bytes(column), len(column))
				}
			case sectionByte:
				for property, column := range part.bytes {
					appendColumn(property, encodingByte, column, len(column))
				}
			}
		}
	}
	for category := uint16(sectionEdgeRows); category <= sectionEdgeProp; category++ {
		for kind := schema.EdgeKind(1); kind < schema.EdgeKindCount; kind++ {
			adjacency := &graph.edges[kind]
			var data []byte
			encoding := uint16(encodingUint)
			switch category {
			case sectionEdgeRows:
				data = flat.Bytes(adjacency.offsets)
			case sectionTargets:
				data, encoding = flat.Bytes(adjacency.targets), encodingNode
			case sectionEdgeProp:
				data, encoding = flat.Bytes(adjacency.properties), encodingString
			}
			if len(data) > 0 {
				sections = append(sections, diskSection{category: category, owner: uint16(kind),
					encoding: encoding, count: uint64(len(data) / 4), data: data})
			}
		}
	}
	return sections
}

func elementSize(encoding uint16) uint64 {
	if encoding == encodingByte {
		return 1
	}
	if encoding >= encodingUint && encoding <= encodingNode {
		return 4
	}
	return 0
}

// Save writes a checksummed, canonical little-endian file via a temporary file
// in the destination directory. Rename replaces the destination atomically on
// platforms that support atomic replacement. Existing mappings remain owned by
// their readers. No graph-sized serialization buffer is allocated.
func (graph *Graph) Save(path string) error {
	if graph.closed {
		return ErrClosed
	}
	if !flat.LittleEndian() || graph.strings.Len() == 0 || graph.starts[1] != 1 {
		return ErrFormat
	}
	sections := graph.sections()
	position := uint64(headerSize + len(sections)*descriptorSize)
	for i := range sections {
		sections[i].offset = align(position)
		sections[i].length = sections[i].count * elementSize(sections[i].encoding)
		position = sections[i].offset + sections[i].length
	}
	header := make([]byte, headerSize+len(sections)*descriptorSize)
	copy(header, fileMagic)
	binary.LittleEndian.PutUint32(header[8:], formatVersion)
	binary.LittleEndian.PutUint32(header[12:], schemaVersion)
	binary.LittleEndian.PutUint64(header[16:], position)
	binary.LittleEndian.PutUint32(header[24:], graph.nodeCount)
	binary.LittleEndian.PutUint32(header[28:], graph.edgeCount)
	binary.LittleEndian.PutUint32(header[32:], uint32(len(sections)))
	for i, section := range sections {
		descriptor := header[headerSize+i*descriptorSize:]
		binary.LittleEndian.PutUint16(descriptor, section.category)
		binary.LittleEndian.PutUint16(descriptor[2:], section.owner)
		binary.LittleEndian.PutUint16(descriptor[4:], section.property)
		binary.LittleEndian.PutUint16(descriptor[6:], section.encoding)
		binary.LittleEndian.PutUint64(descriptor[8:], section.count)
		binary.LittleEndian.PutUint64(descriptor[16:], section.offset)
		binary.LittleEndian.PutUint64(descriptor[24:], section.length)
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".goern-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() {
		if file != nil {
			_ = file.Close()
		}
		_ = os.Remove(temporary)
	}()
	hasher := sha256.New()
	writer := io.MultiWriter(file, hasher)
	if _, err = writer.Write(header); err != nil {
		return err
	}
	position = uint64(len(header))
	var padding [8]byte
	for _, section := range sections {
		if _, err = writer.Write(padding[:section.offset-position]); err != nil {
			return err
		}
		switch section.category {
		case sectionOffsets:
			_, err = graph.strings.WriteOffsetsTo(writer)
		case sectionStrings:
			_, err = graph.strings.WriteDataTo(writer)
		default:
			_, err = writer.Write(section.data)
		}
		if err != nil {
			return err
		}
		position = section.offset + section.length
	}
	if _, err = file.WriteAt(hasher.Sum(nil), checksumStart); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	file = nil
	return os.Rename(temporary, path)
}

// Open maps a regular file read-only, validates its checksum, directory,
// columns, string references and CSR endpoints, and returns zero-copy views.
// Validation is O(file bytes + nodes + edges), and deliberately touches pages.
// A mapped file must never be modified or truncated in place by another process.
func Open(path string) (*Graph, error) {
	if !flat.LittleEndian() {
		return nil, fmt.Errorf("%w: big-endian mapping is unsupported", ErrFormat)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() < headerSize || uint64(info.Size()) > uint64(int(^uint(0)>>1)) {
		return nil, fmt.Errorf("%w: invalid file size or type", ErrFormat)
	}
	data, err := mapFile(file, int(info.Size()))
	if err != nil {
		return nil, err
	}
	result, err := decode(data)
	if err != nil {
		_ = unmapFile(data)
		return nil, err
	}
	result.mapped = data
	return result, nil
}

func decode(data []byte) (*Graph, error) {
	invalid := func(reason string) (*Graph, error) { return nil, fmt.Errorf("%w: %s", ErrFormat, reason) }
	if len(data) < headerSize || string(data[:8]) != fileMagic ||
		binary.LittleEndian.Uint32(data[8:]) != formatVersion ||
		binary.LittleEndian.Uint32(data[12:]) != schemaVersion ||
		binary.LittleEndian.Uint64(data[16:]) != uint64(len(data)) ||
		binary.LittleEndian.Uint32(data[36:]) != 0 || binary.LittleEndian.Uint64(data[72:]) != 0 {
		return invalid("header")
	}
	hasher := sha256.New()
	_, _ = hasher.Write(data[:checksumStart])
	_, _ = hasher.Write(make([]byte, checksumEnd-checksumStart))
	_, _ = hasher.Write(data[checksumEnd:])
	if !bytes.Equal(hasher.Sum(nil), data[checksumStart:checksumEnd]) {
		return invalid("checksum")
	}
	count := uint64(binary.LittleEndian.Uint32(data[32:]))
	if count < 3 || count > uint64(maxSections) || count > uint64(len(data)-headerSize)/descriptorSize {
		return invalid("section count")
	}
	result := &Graph{nodeCount: binary.LittleEndian.Uint32(data[24:]),
		edgeCount: binary.LittleEndian.Uint32(data[28:])}
	if result.nodeCount == math.MaxUint32 {
		return invalid("node limit")
	}
	position := uint64(headerSize) + count*descriptorSize
	var lastKey uint64
	var stringOffsets []uint32
	for i := uint64(0); i < count; i++ {
		descriptor := data[headerSize+i*descriptorSize:]
		section := diskSection{
			category: binary.LittleEndian.Uint16(descriptor), owner: binary.LittleEndian.Uint16(descriptor[2:]),
			property: binary.LittleEndian.Uint16(descriptor[4:]), encoding: binary.LittleEndian.Uint16(descriptor[6:]),
			count: binary.LittleEndian.Uint64(descriptor[8:]), offset: binary.LittleEndian.Uint64(descriptor[16:]),
			length: binary.LittleEndian.Uint64(descriptor[24:]),
		}
		key := uint64(section.category)<<32 | uint64(section.owner)<<16 | uint64(section.property)
		size := elementSize(section.encoding)
		if key <= lastKey || section.offset != align(position) || section.offset > uint64(len(data)) ||
			size == 0 || section.count > uint64(len(data))/size || section.length != section.count*size ||
			section.length > uint64(len(data))-section.offset {
			return invalid("section extent, order or encoding")
		}
		for _, value := range data[position:section.offset] {
			if value != 0 {
				return invalid("nonzero padding")
			}
		}
		payload := data[section.offset : section.offset+section.length]
		if err := result.loadSection(section, payload, &stringOffsets); err != nil {
			return nil, fmt.Errorf("%w: section %d: %v", ErrFormat, i, err)
		}
		position = section.offset + section.length
		lastKey = key
	}
	if position != uint64(len(data)) || result.starts[1] != 1 || result.strings.Len() == 0 {
		return invalid("missing required section or trailing bytes")
	}
	if err := result.validateEdges(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	return result, nil
}

func (graph *Graph) loadSection(section diskSection, payload []byte, stringOffsets *[]uint32) error {
	if section.category <= sectionStrings {
		if section.owner != 0 || section.property != 0 {
			return errors.New("unexpected section owner or property")
		}
		switch section.category {
		case sectionStarts:
			if section.count != uint64(len(graph.starts)) || section.encoding != encodingUint {
				return errors.New("node partition length or encoding")
			}
			values, err := flat.View[uint32](payload)
			if err != nil {
				return err
			}
			copy(graph.starts[:], values)
			if values[0] != 1 || values[1] != 1 || values[len(values)-1] != graph.nodeCount+1 {
				return errors.New("node partition bounds")
			}
			for i := 1; i < len(values); i++ {
				if values[i] < values[i-1] {
					return errors.New("node partition order")
				}
			}
		case sectionOffsets:
			if section.encoding != encodingUint {
				return errors.New("string offset encoding")
			}
			values, err := flat.View[uint32](payload)
			*stringOffsets = values
			return err
		case sectionStrings:
			if section.encoding != encodingByte {
				return errors.New("string data encoding")
			}
			table, err := intern.View(payload, *stringOffsets)
			graph.strings = table
			return err
		default:
			return errors.New("unknown section")
		}
		return nil
	}
	if section.category <= sectionByte {
		if section.owner == 0 || section.owner >= uint16(schema.NodeKindCount) || section.property == 0 ||
			section.count == 0 || section.count != uint64(graph.starts[section.owner+1]-graph.starts[section.owner]) {
			return errors.New("property partition or length")
		}
		part := &graph.parts[section.owner]
		switch section.category {
		case sectionString:
			if section.property >= uint16(schema.StringPropertyCount) || section.encoding != encodingString {
				return ErrProperty
			}
			values, err := flat.View[schema.StringID](payload)
			if err != nil {
				return err
			}
			for _, value := range values {
				if uint32(value) >= graph.strings.Len() {
					return errors.New("dangling string reference")
				}
			}
			part.strings[section.property] = values
		case sectionUint:
			if section.property >= uint16(schema.UintPropertyCount) || section.encoding != encodingUint {
				return ErrProperty
			}
			values, err := flat.View[uint32](payload)
			part.uints[section.property] = values
			return err
		case sectionInt:
			if section.property >= uint16(schema.IntPropertyCount) || section.encoding != encodingInt {
				return ErrProperty
			}
			values, err := flat.View[int32](payload)
			part.ints[section.property] = values
			return err
		case sectionByte:
			if section.property >= uint16(schema.BytePropertyCount) || section.encoding != encodingByte {
				return ErrProperty
			}
			for _, value := range payload {
				property := schema.ByteProperty(section.property)
				if ((property == schema.IsExternal || property == schema.IsVariadic) && value > 1) ||
					(property == schema.EvaluationStrategy && value > schema.BySharing) ||
					(property == schema.DispatchType && value > schema.InlinedDispatch) {
					return errors.New("invalid byte enumeration")
				}
			}
			part.bytes[section.property] = payload
		}
		return nil
	}
	if section.owner == 0 || section.owner >= uint16(schema.EdgeKindCount) ||
		section.property != 0 || section.count == 0 {
		return errors.New("edge owner, property or length")
	}
	adjacency := &graph.edges[section.owner]
	switch section.category {
	case sectionEdgeRows:
		if section.encoding != encodingUint || section.count != uint64(graph.nodeCount)+1 {
			return errors.New("CSR offset encoding or length")
		}
		values, err := flat.View[uint32](payload)
		adjacency.offsets = values
		return err
	case sectionTargets:
		if section.encoding != encodingNode {
			return errors.New("CSR target encoding")
		}
		values, err := flat.View[schema.NodeID](payload)
		adjacency.targets = values
		return err
	case sectionEdgeProp:
		if section.encoding != encodingString {
			return errors.New("CSR property encoding")
		}
		values, err := flat.View[schema.StringID](payload)
		adjacency.properties = values
		return err
	default:
		return errors.New("unknown section category")
	}
}

func (graph *Graph) validateEdges() error {
	var total uint64
	for _, adjacency := range graph.edges {
		if len(adjacency.offsets) == 0 && len(adjacency.targets) == 0 && len(adjacency.properties) == 0 {
			continue
		}
		if len(adjacency.offsets) != int(graph.nodeCount)+1 || len(adjacency.targets) == 0 ||
			adjacency.offsets[0] != 0 || uint64(adjacency.offsets[len(adjacency.offsets)-1]) != uint64(len(adjacency.targets)) ||
			(len(adjacency.properties) != 0 && len(adjacency.properties) != len(adjacency.targets)) {
			return errors.New("inconsistent CSR dimensions")
		}
		for i := 1; i < len(adjacency.offsets); i++ {
			start, end := adjacency.offsets[i-1], adjacency.offsets[i]
			if start > end || uint64(end) > uint64(len(adjacency.targets)) {
				return errors.New("invalid CSR offset")
			}
			for index := start; index < end; index++ {
				target := adjacency.targets[index]
				if target == 0 || uint32(target) > graph.nodeCount ||
					(index > start && target < adjacency.targets[index-1]) {
					return errors.New("invalid CSR target or order")
				}
				if len(adjacency.properties) > 0 &&
					(uint32(adjacency.properties[index]) >= graph.strings.Len() ||
						(index > start && target == adjacency.targets[index-1] &&
							adjacency.properties[index] < adjacency.properties[index-1])) {
					return errors.New("invalid edge string reference or order")
				}
			}
		}
		total += uint64(len(adjacency.targets))
	}
	if total != uint64(graph.edgeCount) {
		return errors.New("edge count mismatch")
	}
	return nil
}
