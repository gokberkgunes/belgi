package term

import (
	"strings"
	"testing"
	"time"
)

// Measure decoding from buffered bytes without polling a terminal.
func BenchmarkDecodeInput(b *testing.B) {
	for _, tc := range []struct {
		name, input string
		want        EventKind
	}{
		{"ascii", "q", EventKey},
		{"utf8", "日", EventKey},
		{"arrow", "\x1b[B", EventKey},
		{"mouse", "\x1b[<0;12;8M", EventMouse},
		{"invalid", "\xff\xfe", EventInvalid},
		{"paste-64KiB", pasteOpener + strings.Repeat("x", 64<<10) + pasteCloser, EventPaste},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var tm Term
			input := []byte(tc.input)
			now := time.Now()
			b.SetBytes(int64(len(input)))
			for b.Loop() {
				tm.input = input
				ev, _ := tm.decodeInput(now)
				if ev.Kind != tc.want || len(tm.input) != 0 || ev.Lossy {
					b.Fatalf("got %v, lossy=%v, %d unread bytes", ev.Kind, ev.Lossy, len(tm.input))
				}
			}
		})
	}
}
