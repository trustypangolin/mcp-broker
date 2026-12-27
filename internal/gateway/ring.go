package gateway

import (
	"bytes"
	"io"
	"strings"
	"sync"

	"github.com/trustypangolin/mcp-broker/internal/redact"
)

// maxPartial is how much of a line without an end is held back before it is written anyway.
const maxPartial = 64 << 10

// ring keeps the last n lines written to it, and optionally tees them to a file. Lines are
// redacted whole, so nothing is written until its line ends.
type ring struct {
	red     *redact.Redactor
	mu      sync.Mutex
	lines   []string
	next    int
	full    bool
	partial []byte
	file    io.WriteCloser
}

func newRing(n int, file io.WriteCloser, red *redact.Redactor) *ring {
	return &ring{lines: make([]string, n), file: file, red: red}
}

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	data := append(r.partial, p...)
	for {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			break
		}
		r.add(strings.TrimRight(string(data[:i]), "\r"))
		data = data[i+1:]
	}
	if len(data) > maxPartial {
		r.add(string(data))
		data = nil
	}
	r.partial = append(r.partial[:0], data...)
	return len(p), nil
}

func (r *ring) add(line string) {
	line = r.red.String(line)
	if r.file != nil {
		io.WriteString(r.file, line+"\n")
	}
	r.lines[r.next] = line
	r.next = (r.next + 1) % len(r.lines)
	if r.next == 0 {
		r.full = true
	}
}

// Tail returns up to n most recent lines, oldest first.
func (r *ring) Tail(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var all []string
	if r.full {
		all = append(all, r.lines[r.next:]...)
	}
	all = append(all, r.lines[:r.next]...)
	if n < len(all) {
		all = all[len(all)-n:]
	}
	return all
}

func (r *ring) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.partial) > 0 {
		r.add(string(r.partial))
		r.partial = nil
	}
	if r.file != nil {
		err := r.file.Close()
		r.file = nil
		return err
	}
	return nil
}

func joinLines(lines []string) string { return strings.Join(lines, "\n") }
