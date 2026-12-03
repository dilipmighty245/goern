package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/spf13/cobra"

	"goern/internal/rpc"
)

// rpcCommand serves JSON-RPC 2.0 over stdin and stdout (Content-Length framing,
// docs/rpc.md). Stdout carries protocol messages only; diagnostics go to stderr.
// Exit codes: 0 after shutdown+exit or end of input, 1 for exit without
// shutdown or a transport/framing failure, 2 for invalid limits, 130 when interrupted.
func rpcCommand() *cobra.Command {
	var limits rpc.Config
	var idle, maxTimeout, grace time.Duration
	command := &cobra.Command{
		Use: "rpc", Short: "Serve bounded graph queries, flows and scans as JSON-RPC 2.0 on stdin/stdout", Args: cobra.NoArgs,
		RunE: func(command *cobra.Command, _ []string) error {
			version := command.Root().Version
			limits.Version, limits.IdleTimeout, limits.MaxTimeout, limits.ShutdownGrace = version, idle, maxTimeout, grace
			if idle == 0 {
				limits.IdleTimeout = -1 // flag value 0 disables expiry
			}
			limits.Capabilities = func() (json.RawMessage, error) {
				var buffer bytes.Buffer
				if code := Execute(context.Background(), []string{"capabilities"}, &buffer, io.Discard, version); code != 0 {
					return nil, errors.New("capabilities failed")
				}
				return json.RawMessage(bytes.TrimSpace(buffer.Bytes())), nil
			}
			server, err := rpc.New(limits)
			if err != nil {
				return usage("invalid limit: %v", err)
			}
			return server.Serve(command.Context(), command.InOrStdin(), command.OutOrStdout())
		},
	}
	flags := command.Flags()
	flags.Int64Var(&limits.MaxRequestBytes, "max-request-bytes", 1<<20, "Largest request frame body accepted")
	flags.Int64Var(&limits.MaxResponseBytes, "max-response-bytes", 16<<20, "Largest response body; results are clipped or refused beyond it")
	flags.IntVar(&limits.MaxConcurrent, "max-concurrent", 0, "Requests executing at once (zero: min(GOMAXPROCS, 4))")
	flags.IntVar(&limits.MaxQueued, "max-queued", 16, "Requests waiting for a slot; more are refused with an overloaded error")
	flags.IntVar(&limits.MaxBatch, "max-batch", 32, "Requests in one JSON-RPC batch")
	flags.IntVar(&limits.MaxGraphs, "max-graphs", 8, "Open graph snapshots, counting closed ones a running query still holds")
	flags.Int64Var(&limits.MaxScratchBytes, "max-scratch-bytes", 128<<20, "Per-request taint scratch cap")
	flags.DurationVar(&idle, "idle-timeout", 10*time.Minute, "Close a graph unused for this long (0 disables)")
	flags.DurationVar(&maxTimeout, "max-timeout", 10*time.Minute, "Largest per-request deadline a client may ask for")
	flags.DurationVar(&grace, "shutdown-grace", 5*time.Second, "Time shutdown lets running requests finish before cancelling them")
	return command
}
