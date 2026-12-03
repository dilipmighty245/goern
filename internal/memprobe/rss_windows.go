package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

func peakRSS() (uint64, error) {
	process, err := syscall.GetCurrentProcess()
	if err != nil {
		return 0, err
	}
	var counters struct {
		size         uint32
		pageFaults   uint32
		peakWorking  uintptr
		working      uintptr
		quotaPeak    uintptr
		quota        uintptr
		quotaNPPeak  uintptr
		quotaNP      uintptr
		pagefile     uintptr
		peakPagefile uintptr
	}
	counters.size = uint32(unsafe.Sizeof(counters))
	procedure := syscall.NewLazyDLL("psapi.dll").NewProc("GetProcessMemoryInfo")
	result, _, callErr := procedure.Call(uintptr(process), uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
	if result == 0 {
		return 0, fmt.Errorf("GetProcessMemoryInfo: %w", callErr)
	}
	return uint64(counters.peakWorking), nil
}
