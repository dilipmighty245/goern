// Package flat contains the only unsafe slice conversions used by the store.
// Callers must validate file bounds and keep the backing allocation or mapping
// alive for the entire lifetime of every returned view.
package flat

import (
	"errors"
	"unsafe"
)

type Scalar interface {
	~uint8 | ~uint32 | ~int32
}

func LittleEndian() bool {
	value := uint16(1)
	return *(*byte)(unsafe.Pointer(&value)) == 1
}

func Bytes[Element Scalar](values []Element) []byte {
	if len(values) == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(values))),
		len(values)*int(unsafe.Sizeof(values[0])))
}

func View[Element Scalar](data []byte) ([]Element, error) {
	var element Element
	size := int(unsafe.Sizeof(element))
	if !LittleEndian() || len(data)%size != 0 {
		return nil, errors.New("flat: unsupported byte order or invalid element length")
	}
	if len(data) == 0 {
		return nil, nil
	}
	if uintptr(unsafe.Pointer(unsafe.SliceData(data)))%unsafe.Alignof(element) != 0 {
		return nil, errors.New("flat: unaligned column")
	}
	return unsafe.Slice((*Element)(unsafe.Pointer(unsafe.SliceData(data))), len(data)/size), nil
}
