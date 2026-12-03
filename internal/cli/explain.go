package cli

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"goern/frontend/golang"
	"goern/frontend/python"
	"goern/passes"
)

// explainParamsCommand is a debugging aid for the receiver-typing pass: it
// reports, per parameter whose classes are unknown, why the callers could not
// type it. It writes no graph.
func explainParamsCommand() *cobra.Command {
	var match string
	var timeout time.Duration
	command := &cobra.Command{
		Use:   "explain-params <source>",
		Short: "Report why Python parameters have unknown classes, as newline-delimited JSON",
		Args:  cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			if !python.Available() {
				return commandError{3, python.ErrUnavailable.Error()}
			}
			if timeout <= 0 {
				return usage("--timeout must be positive")
			}
			ctx, cancel := context.WithTimeout(command.Context(), timeout)
			defer cancel()
			store, _, err := python.Parse(ctx, arguments[0], golang.Options{MaxFileBytes: golang.DefaultMaxFileBytes})
			if err != nil {
				return err
			}
			encoder := json.NewEncoder(command.OutOrStdout())
			var failure error
			enriched, _, err := passes.Run(ctx, store, passes.Options{Diagnose: func(diagnosis passes.ParameterDiagnosis) {
				if failure == nil && (match == "" || strings.Contains(diagnosis.Method+"."+diagnosis.Parameter, match)) {
					failure = encoder.Encode(diagnosis)
				}
			}})
			if err != nil {
				store.Close()
				return err
			}
			enriched.Close()
			return failure
		},
	}
	command.Flags().StringVar(&match, "match", "", "Only report parameters whose method.parameter full name contains this text")
	command.Flags().DurationVar(&timeout, "timeout", 2*time.Minute, "Analysis time budget")
	return command
}
