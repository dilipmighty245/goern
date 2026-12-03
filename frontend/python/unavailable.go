//go:build !cgo

package python

import (
	"context"

	"goern/frontend"
)

func Available() bool { return false }

func lowerFile(_ context.Context, _ string, _ []byte, _ frontend.Builder) error {
	return ErrUnavailable
}
