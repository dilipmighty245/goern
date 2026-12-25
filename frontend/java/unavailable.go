//go:build !cgo

package java

import (
	"context"

	"goern/frontend"
)

func Available() bool { return false }

func lowerFile(_ context.Context, _ string, _ []byte, _ frontend.Builder, _ map[string]struct{}) error {
	return ErrUnavailable
}
