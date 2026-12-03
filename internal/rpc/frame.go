package rpc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Framing is the Language Server Protocol base protocol: every message is a
// header block of "Name: value\r\n" lines, a blank line, and exactly
// Content-Length bytes of UTF-8 JSON. Content-Type is accepted and ignored.
// A frame never contains more than one JSON-RPC message (a batch is one JSON array).
const (
	maxHeaderLineBytes = 1024
	maxHeaderLines     = 16
	// maxDrainBytes is the largest oversized body that is read and discarded so
	// that the stream stays in sync after an "invalid request" answer. A larger
	// claim ends the session: reading it would let a client pin the server.
	maxDrainBytes = 1 << 30
)

// ErrFrame reports a violation of the framing that cannot be resynchronized.
var ErrFrame = errors.New("rpc: malformed frame")

// errTooLarge is returned with the declared length; the body has been drained.
type errTooLarge struct{ declared int64 }

func (e errTooLarge) Error() string {
	return fmt.Sprintf("rpc: request of %d bytes exceeds the limit", e.declared)
}

// frameReader reads bounded frames. It owns no goroutine.
type frameReader struct {
	in  *bufio.Reader
	max int64
}

func newFrameReader(in io.Reader, maxBody int64) *frameReader {
	return &frameReader{in: bufio.NewReaderSize(in, 4096), max: maxBody}
}

// readLine reads one header line of at most maxHeaderLineBytes, without the terminator.
func (r *frameReader) readLine() (string, error) {
	var line []byte
	for {
		chunk, err := r.in.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxHeaderLineBytes {
			return "", fmt.Errorf("%w: header line exceeds %d bytes", ErrFrame, maxHeaderLineBytes)
		}
		switch {
		case err == nil:
			text := string(line)
			if !strings.HasSuffix(text, "\r\n") {
				return "", fmt.Errorf("%w: header line does not end in CRLF", ErrFrame)
			}
			return text[:len(text)-2], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
			return "", fmt.Errorf("%w: end of input inside a header", ErrFrame)
		default:
			return "", err
		}
	}
}

// next returns the body of the next frame. io.EOF means the input ended
// cleanly between frames. An errTooLarge means the body was discarded and the
// next call continues with the following frame. Any other error is fatal.
func (r *frameReader) next() ([]byte, error) {
	length := int64(-1)
	for lines := 0; ; lines++ {
		if lines > maxHeaderLines {
			return nil, fmt.Errorf("%w: more than %d header lines", ErrFrame, maxHeaderLines)
		}
		line, err := r.readLine()
		if err != nil {
			return nil, err
		}
		if line == "" {
			break
		}
		name, value, found := strings.Cut(line, ":")
		if !found || strings.TrimSpace(name) != name || name == "" {
			return nil, fmt.Errorf("%w: invalid header %q", ErrFrame, truncateForError(line))
		}
		if strings.EqualFold(name, "Content-Length") {
			if length >= 0 {
				return nil, fmt.Errorf("%w: duplicate Content-Length", ErrFrame)
			}
			value = strings.TrimSpace(value)
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil || parsed < 0 || value[0] == '+' {
				return nil, fmt.Errorf("%w: invalid Content-Length %q", ErrFrame, truncateForError(value))
			}
			length = parsed
		}
	}
	if length < 0 {
		return nil, fmt.Errorf("%w: missing Content-Length", ErrFrame)
	}
	if length > r.max {
		if length > maxDrainBytes {
			return nil, fmt.Errorf("%w: declared length %d exceeds the drain limit", ErrFrame, length)
		}
		if _, err := io.CopyN(io.Discard, r.in, length); err != nil {
			return nil, fmt.Errorf("%w: end of input inside an oversized body", ErrFrame)
		}
		return nil, errTooLarge{length}
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r.in, body); err != nil {
		return nil, fmt.Errorf("%w: end of input inside a body", ErrFrame)
	}
	return body, nil
}

func truncateForError(text string) string {
	if len(text) > 40 {
		return text[:40] + "..."
	}
	return text
}

// appendFrame appends the framed message to dst.
func appendFrame(dst, body []byte) []byte {
	dst = append(dst, "Content-Length: "...)
	dst = strconv.AppendInt(dst, int64(len(body)), 10)
	dst = append(dst, "\r\n\r\n"...)
	return append(dst, body...)
}
