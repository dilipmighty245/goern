package flat

import (
	"testing"
	"unsafe"
)

func TestBorrowedViews(tester *testing.T) {
	if !LittleEndian() {
		tester.Skip("direct mapping requires little endian")
	}
	values := []uint32{1, 0xffffffff, 123}
	data := Bytes(values)
	view, err := View[uint32](data)
	if err != nil || len(view) != 3 || unsafe.SliceData(view) != unsafe.SliceData(values) {
		tester.Fatalf("not a borrowed view: %v", err)
	}
	if _, err := View[uint32](data[1:]); err == nil {
		tester.Fatal("accepted truncated element")
	}
	if _, err := View[uint32](data[1:5]); err == nil {
		tester.Fatal("accepted unaligned element")
	}
	if view, err := View[int32](nil); err != nil || len(view) != 0 {
		tester.Fatalf("empty view: %v", err)
	}
}
