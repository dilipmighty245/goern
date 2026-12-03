package rpc

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"testing"
)

// FuzzFramingAndDecoder feeds arbitrary bytes through the frame reader and the
// JSON-RPC decoder. Invariants: no panic, no body above the limit, every
// request is either valid (id and params are valid JSON of the right shape)
// or carries an error, and every response marshals to valid JSON.
func FuzzFramingAndDecoder(f *testing.F) {
	f.Add([]byte("Content-Length: 55\r\n\r\n" + `{"jsonrpc":"2.0","id":1,"method":"capabilities","params":{}}`))
	f.Add([]byte("Content-Length: 2\r\n\r\n[]Content-Length: 3\r\n\r\n[1]"))
	f.Add([]byte("Content-Length: 99999999\r\n\r\n"))
	f.Add([]byte("Content-Length: 80\r\nContent-Type: x\r\n\r\n" + `[{"jsonrpc":"2.0","id":"a","method":"graph.open","params":{"path":1}},{"foo":1},null]`))
	f.Add([]byte("Content-Length: 1\n\n1"))
	f.Add(appendFrame(nil, []byte(`{"jsonrpc":"2.0","method":"$/cancel","params":{"id":[1]}}`)))
	f.Fuzz(func(t *testing.T, data []byte) {
		const limit = 1024
		reader := newFrameReader(bytes.NewReader(data), limit)
		for frames := 0; frames < 64; frames++ {
			body, err := reader.next()
			if err != nil {
				var large errTooLarge
				if errors.As(err, &large) {
					if large.declared <= limit {
						t.Fatalf("declared %d reported as too large", large.declared)
					}
					continue
				}
				if !errors.Is(err, io.EOF) && !errors.Is(err, ErrFrame) {
					t.Fatalf("unexpected error %v", err)
				}
				return
			}
			if len(body) > limit {
				t.Fatalf("body of %d bytes over the limit", len(body))
			}
			parsed := decode(body, 8)
			if parsed.fatal != nil {
				checkResponse(t, *parsed.fatal)
				continue
			}
			if len(parsed.requests) == 0 || len(parsed.requests) > 8 {
				t.Fatalf("%d requests", len(parsed.requests))
			}
			for _, r := range parsed.requests {
				if r.invalid != nil {
					checkResponse(t, response{ID: r.ID, Err: r.invalid})
					continue
				}
				if r.Method == "" {
					t.Fatal("valid request without a method")
				}
				if r.ID != nil && !json.Valid(r.ID) {
					t.Fatalf("invalid id %q", r.ID)
				}
				if r.Params != nil && (!json.Valid(r.Params) || r.Params[0] != '{') {
					t.Fatalf("invalid params %q", r.Params)
				}
				var sink struct {
					Graph string  `json:"graph"`
					Name  *string `json:"name"`
					Limit int     `json:"limit"`
				}
				if err := decodeParams(r.Params, &sink); err != nil {
					checkResponse(t, response{ID: r.ID, Err: err})
				}
				checkResponse(t, response{ID: r.ID, Result: json.RawMessage("null")})
			}
		}
	})
}

func checkResponse(t *testing.T, r response) {
	t.Helper()
	encoded := r.marshal()
	if !json.Valid(encoded) {
		t.Fatalf("response is not JSON: %q", encoded)
	}
	framed := appendFrame(nil, encoded)
	body, err := newFrameReader(bytes.NewReader(framed), int64(len(encoded))).next()
	if err != nil || !bytes.Equal(body, encoded) {
		t.Fatalf("frame round trip: %v", err)
	}
}
