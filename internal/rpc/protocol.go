package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// JSON-RPC 2.0 error codes. The standard codes are used for protocol errors;
// the -32000..-32099 range carries Goern outcomes. Every error object has a
// data member {"exit_code": n, "kind": "..."} where exit_code is the meaning
// the same condition has for the command line (plan section 11.1).
const (
	CodeParse          = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeInternal       = -32603

	CodeOperational  = -32000 // exit 1: parsing, persistence, query or output failure
	CodeUnsupported  = -32001 // exit 3: unsupported language or capability
	CodeDeadline     = -32002 // exit 124: the request deadline expired
	CodeCancelled    = -32003 // exit 130: cancelled by $/cancel, shutdown or disconnect
	CodeOverloaded   = -32004 // exit 1: concurrency and queue limits are full; retry later
	CodeTooLarge     = -32005 // exit 2: request or response exceeds its byte limit
	CodeUnknownGraph = -32006 // exit 2: unknown, closed or idle-expired graph session
	CodeGraphLimit   = -32007 // exit 1: too many open graphs
	CodeShuttingDown = -32008 // exit 1: the server no longer accepts work
)

// Error is a JSON-RPC error object.
type Error struct {
	Code    int       `json:"code"`
	Message string    `json:"message"`
	Data    ErrorData `json:"data"`
}

// ErrorData is the data member of every error produced by this server.
type ErrorData struct {
	ExitCode int    `json:"exit_code"`
	Kind     string `json:"kind"`
	// Truncated is set by errors that report a partial outcome.
	Detail string `json:"detail,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

func newError(code int, exit int, kind, format string, values ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, values...), Data: ErrorData{ExitCode: exit, Kind: kind}}
}

func usageError(format string, values ...any) *Error {
	return newError(CodeInvalidParams, 2, "usage", format, values...)
}

func unsupportedError(format string, values ...any) *Error {
	return newError(CodeUnsupported, 3, "unsupported", format, values...)
}

// classify maps any handler error to the JSON-RPC error that carries the CLI exit meaning.
// The request context decides between cancellation and deadline because frontends wrap
// the context errors in their own types.
func classify(ctx context.Context, err error) *Error {
	var rpcErr *Error
	switch {
	case errors.As(err, &rpcErr):
		return rpcErr
	case errors.Is(err, context.DeadlineExceeded):
		return newError(CodeDeadline, 124, "deadline", "the request deadline expired")
	case errors.Is(err, context.Canceled):
		return newError(CodeCancelled, 130, "cancelled", "the request was cancelled")
	}
	switch ctx.Err() {
	case context.DeadlineExceeded:
		return newError(CodeDeadline, 124, "deadline", "the request deadline expired: %v", err)
	case context.Canceled:
		return newError(CodeCancelled, 130, "cancelled", "the request was cancelled: %v", err)
	}
	return newError(CodeOperational, 1, "operational", "%v", err)
}

// request is one decoded JSON-RPC request or notification.
type request struct {
	ID     json.RawMessage // nil for a notification
	Method string
	Params json.RawMessage
	// invalid is set when the element is structurally invalid; the id (if
	// recoverable) is kept so that the error response can carry it.
	invalid *Error
}

func (r request) notification() bool { return r.ID == nil }

// response is one JSON-RPC response. ID is the raw id or null.
type response struct {
	ID     json.RawMessage
	Result json.RawMessage
	Err    *Error
}

func (r response) marshal() []byte {
	id := r.ID
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	var buffer bytes.Buffer
	buffer.WriteString(`{"jsonrpc":"2.0","id":`)
	buffer.Write(id)
	if r.Err != nil {
		encoded, _ := json.Marshal(r.Err)
		buffer.WriteString(`,"error":`)
		buffer.Write(encoded)
	} else {
		result := r.Result
		if len(result) == 0 {
			result = json.RawMessage("null")
		}
		buffer.WriteString(`,"result":`)
		buffer.Write(result)
	}
	buffer.WriteByte('}')
	return buffer.Bytes()
}

// decoded is the parse of one frame body.
type decoded struct {
	batch    bool
	requests []request
	// fatal is a response to send instead of dispatching (parse error, empty or oversized batch).
	fatal *response
}

// decode parses one frame body as a request or a batch. It never panics and
// allocates no more than a small multiple of len(body). maxBatch bounds the
// elements of a batch.
func decode(body []byte, maxBatch int) decoded {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) == 0 {
		return decoded{fatal: &response{Err: newError(CodeParse, 2, "usage", "empty message")}}
	}
	if trimmed[0] == '[' {
		var elements []json.RawMessage
		if err := strictUnmarshal(trimmed, &elements); err != nil {
			return decoded{fatal: &response{Err: newError(CodeParse, 2, "usage", "invalid JSON: %v", err)}}
		}
		if len(elements) == 0 {
			return decoded{fatal: &response{Err: newError(CodeInvalidRequest, 2, "usage", "an empty batch is invalid")}}
		}
		if len(elements) > maxBatch {
			return decoded{fatal: &response{Err: newError(CodeInvalidRequest, 2, "usage", "a batch has at most %d requests", maxBatch)}}
		}
		out := decoded{batch: true, requests: make([]request, len(elements))}
		for i, element := range elements {
			out.requests[i] = decodeOne(element)
		}
		return out
	}
	if !json.Valid(trimmed) {
		var probe any
		err := strictUnmarshal(trimmed, &probe)
		return decoded{fatal: &response{Err: newError(CodeParse, 2, "usage", "invalid JSON: %v", err)}}
	}
	return decoded{requests: []request{decodeOne(trimmed)}}
}

// strictUnmarshal rejects trailing data after the value.
func strictUnmarshal(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if _, err := decoder.Token(); err == nil {
		return errors.New("unexpected data after the JSON value")
	}
	return nil
}

func decodeOne(raw json.RawMessage) request {
	if !json.Valid(raw) {
		return request{invalid: newError(CodeParse, 2, "usage", "invalid JSON")}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return request{invalid: newError(CodeInvalidRequest, 2, "usage", "a request must be a JSON object")}
	}
	var out request
	if id, present := fields["id"]; present {
		switch trimmedID := bytes.TrimSpace(id); {
		case len(trimmedID) > 0 && trimmedID[0] == '"', len(trimmedID) > 0 && (trimmedID[0] == '-' || (trimmedID[0] >= '0' && trimmedID[0] <= '9')):
			if len(trimmedID) > 256 {
				return request{invalid: newError(CodeInvalidRequest, 2, "usage", "id is longer than 256 bytes")}
			}
			out.ID = append(json.RawMessage(nil), trimmedID...)
		default:
			return request{invalid: newError(CodeInvalidRequest, 2, "usage", "id must be a string or a number")}
		}
	}
	var version string
	if err := json.Unmarshal(fields["jsonrpc"], &version); err != nil || version != "2.0" {
		out.invalid = newError(CodeInvalidRequest, 2, "usage", `"jsonrpc" must be "2.0"`)
		return out
	}
	if err := json.Unmarshal(fields["method"], &out.Method); err != nil || out.Method == "" {
		out.invalid = newError(CodeInvalidRequest, 2, "usage", "method must be a non-empty string")
		return out
	}
	if params, present := fields["params"]; present {
		trimmedParams := bytes.TrimSpace(params)
		if len(trimmedParams) == 0 || (trimmedParams[0] != '{' && trimmedParams[0] != 'n') {
			out.invalid = newError(CodeInvalidParams, 2, "usage", "params must be an object")
			return out
		}
		if trimmedParams[0] == '{' {
			out.Params = params
		}
	}
	return out
}

// decodeParams decodes params strictly: unknown fields are an error.
func decodeParams(raw json.RawMessage, target any) *Error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return usageError("invalid params: %v", err)
	}
	return nil
}
