//go:build !cgo

package javascript

import (
	"context"

	"goern/frontend"
)

func Available() bool { return false }

func lowerFile(_ context.Context, _ string, _ []byte, _ frontend.Builder) error {
	return ErrUnavailable
}

var allowancePerByte int64 = 768
