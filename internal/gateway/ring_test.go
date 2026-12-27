package gateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/trustypangolin/mcp-broker/internal/redact"
)

type closeBuf struct{ bytes.Buffer }

func (*closeBuf) Close() error { return nil }

func TestRingRedactsWhatItWritesToTheLog(t *testing.T) {
	red := redact.New()
	red.Add("s3cret-value")
	var file closeBuf
	r := newRing(10, &file, red)
	// The secret arrives split over two writes, and again on a last line with no end.
	for _, p := range []string{"key is s3cr", "et-value\r\nnext\n", "last s3cret-value"} {
		if n, err := r.Write([]byte(p)); n != len(p) || err != nil {
			t.Fatal(n, err)
		}
	}
	r.Close()
	want := "key is <redacted>\nnext\nlast <redacted>"
	if got := strings.TrimSpace(file.String()); got != want {
		t.Errorf("file:\n%s", got)
	}
	if got := joinLines(r.Tail(10)); got != want {
		t.Errorf("tail:\n%s", got)
	}
}
