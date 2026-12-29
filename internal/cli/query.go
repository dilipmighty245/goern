package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"goern/cpg/graph"
	"goern/cpg/schema"
)

func queryCommand() *cobra.Command {
	var kindName, name, nameRegex, fullNameRegex, edgeName string
	var from uint32
	var limit, maxStringBytes int
	var timeout time.Duration
	command := &cobra.Command{
		Use: "query <graph.cpg>", Short: "Stream node filters or outgoing neighbors as newline-delimited JSON",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, arguments []string) error {
			if limit < 1 || limit > 100000 || maxStringBytes < 1 || maxStringBytes > 1<<20 || timeout <= 0 {
				return usage("--limit must be 1..100000, --max-string-bytes 1..1048576, and --timeout positive")
			}
			kind := schema.InvalidNode
			if kindName != "" {
				var valid bool
				kind, valid = schema.ParseNodeKind(strings.ToUpper(kindName))
				if !valid {
					return usage("unknown node kind %q", kindName)
				}
			}
			edge, valid := schema.ParseEdgeKind(strings.ToUpper(edgeName))
			if !valid {
				return usage("unknown edge kind %q", edgeName)
			}
			if command.Flags().Changed("edge") && !command.Flags().Changed("from") {
				return usage("--edge requires --from")
			}
			var pattern *regexp.Regexp
			if command.Flags().Changed("name-regex") {
				var err error
				pattern, err = regexp.Compile(nameRegex)
				if err != nil {
					return usage("invalid --name-regex: %v", err)
				}
			}
			var fullName *regexp.Regexp
			if fullNameRegex != "" {
				var err error
				fullName, err = regexp.Compile(`^(?:` + fullNameRegex + `)$`)
				if err != nil {
					return usage("invalid --full-name-regex: %v", err)
				}
			}
			ctx, cancel := context.WithTimeout(command.Context(), timeout)
			defer cancel()
			if err := ctx.Err(); err != nil {
				return err
			}
			store, err := graph.Open(arguments[0])
			if err != nil {
				return fmt.Errorf("open Goern CPG: %w", err)
			}
			defer store.Close()
			if err := ctx.Err(); err != nil {
				return err
			}
			if command.Flags().Changed("from") && (from == 0 || from > store.NodeCount()) {
				return usage("--from must identify an existing node (1..%d)", store.NodeCount())
			}
			encoder := json.NewEncoder(command.OutOrStdout())
			returned, visited, truncated := 0, uint64(0), false
			visit := func(id schema.NodeID, property schema.StringID) (bool, error) {
				if err := ctx.Err(); err != nil {
					return false, err
				}
				visited++
				if kind.Valid() && store.NodeKind(id) != kind {
					return true, nil
				}
				actualName := store.String(id, schema.Name)
				if (command.Flags().Changed("name") && actualName != name) ||
					(pattern != nil && !pattern.MatchString(actualName)) {
					return true, nil
				}
				if fullName != nil && !fullName.MatchString(store.String(id, schema.MethodFullName)) {
					return true, nil
				}
				if returned == limit {
					truncated = true
					return false, nil
				}
				if err := encoder.Encode(describeNode(store, id, property, maxStringBytes)); err != nil {
					return false, err
				}
				returned++
				return true, nil
			}
			if from != 0 {
				cursor := store.Out(schema.NodeID(from), edge)
				for cursor.Next() {
					more, err := visit(cursor.Node(), cursor.Property())
					if err != nil {
						return err
					}
					if !more {
						break
					}
				}
			} else {
				first, end := schema.NodeID(1), schema.NodeID(store.NodeCount()+1)
				if kind.Valid() {
					first, end = store.NodeRange(kind)
				}
				for id := first; id < end; id++ {
					more, err := visit(id, 0)
					if err != nil {
						return err
					}
					if !more {
						break
					}
				}
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return encoder.Encode(struct {
				Type      string `json:"type"`
				Returned  int    `json:"returned"`
				Visited   uint64 `json:"visited"`
				Truncated bool   `json:"truncated"`
			}{"summary", returned, visited, truncated})
		},
	}
	command.Flags().StringVar(&kindName, "kind", "", "Node kind, for example METHOD or CALL")
	command.Flags().StringVar(&name, "name", "", "Exact node name")
	command.Flags().StringVar(&nameRegex, "name-regex", "", "Go regular expression for the node name")
	command.Flags().StringVar(&fullNameRegex, "full-name-regex", "", "Regular expression the node's whole full name must match, for example org[.]slf4j[.]Logger[.]warn:.*")
	command.Flags().Uint32Var(&from, "from", 0, "Return outgoing neighbors of this node ID")
	command.Flags().StringVar(&edgeName, "edge", "AST", "Outgoing edge label, used with --from")
	command.Flags().IntVar(&limit, "limit", 100, "Maximum node records to return")
	command.Flags().IntVar(&maxStringBytes, "max-string-bytes", 1024, "Maximum bytes per string field in node output")
	command.Flags().DurationVar(&timeout, "timeout", 5*time.Second, "Node traversal time budget")
	command.MarkFlagsMutuallyExclusive("name", "name-regex")
	command.AddCommand(flowsCommand(), callGraphCommand(), callPathsCommand())
	return command
}

type nodeRecord struct {
	Type            string        `json:"type"`
	ID              schema.NodeID `json:"id"`
	Kind            string        `json:"kind"`
	Name            string        `json:"name,omitempty"`
	FullName        string        `json:"full_name,omitempty"`
	Code            string        `json:"code,omitempty"`
	Filename        string        `json:"filename,omitempty"`
	Line            uint32        `json:"line,omitempty"`
	Column          uint32        `json:"column,omitempty"`
	Order           uint32        `json:"order,omitempty"`
	ArgumentIndex   int32         `json:"argument_index,omitempty"`
	Index           int32         `json:"index,omitempty"`
	TypeFullName    string        `json:"type_full_name,omitempty"`
	MethodFullName  string        `json:"method_full_name,omitempty"`
	EdgeProperty    string        `json:"edge_property,omitempty"`
	TruncatedFields []string      `json:"truncated_fields,omitempty"`
}

func describeNode(store *graph.Graph, id schema.NodeID, property schema.StringID, maximum int) nodeRecord {
	record := nodeRecord{Type: "node", ID: id, Kind: store.NodeKind(id).String(),
		Line: store.Uint(id, schema.LineNumber), Column: store.Uint(id, schema.ColumnNumber),
		Order: store.Uint(id, schema.Order), ArgumentIndex: store.Int(id, schema.ArgumentIndex),
		Index: store.Int(id, schema.Index)}
	clip := func(field, value string) string {
		if len(value) <= maximum {
			return value
		}
		end := maximum
		for end > 0 && !utf8.RuneStart(value[end]) {
			end--
		}
		record.TruncatedFields = append(record.TruncatedFields, field)
		return value[:end]
	}
	record.Name = clip("name", store.String(id, schema.Name))
	record.FullName = clip("full_name", store.String(id, schema.FullName))
	record.Code = clip("code", store.String(id, schema.Code))
	record.Filename = clip("filename", store.String(id, schema.Filename))
	record.TypeFullName = clip("type_full_name", store.String(id, schema.TypeFullName))
	record.MethodFullName = clip("method_full_name", store.String(id, schema.MethodFullName))
	record.EdgeProperty = clip("edge_property", store.InternedString(property))
	return record
}
