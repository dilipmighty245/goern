//go:build !linux && !darwin && !windows && !freebsd && !netbsd && !openbsd && !dragonfly

package graph

import (
	"errors"
	"os"
)

func mapFile(_ *os.File, _ int) ([]byte, error) {
	return nil, errors.New("graph: memory mapping is unsupported on this operating system")
}

func unmapFile(_ []byte) error { return nil }
