package widget

import (
	"fmt"
	"strings"
	"testing"
)

// BenchmarkEditorFirstLine measures the first Line after a large paste into
// an empty editor. The editor is new each time, so the scroll position
// starts at 0 and Line has to find it.
func BenchmarkEditorFirstLine(b *testing.B) {
	for _, kind := range []struct{ name, unit string }{
		{"ascii", "a"}, {"cjk", "日"}, {"marks", "é"},
	} {
		for _, kib := range []int{8, 16, 32, 64} {
			text := strings.Repeat(kind.unit, (kib<<10)/len(kind.unit))
			b.Run(fmt.Sprintf("%s/%dKiB", kind.name, kib), func(b *testing.B) {
				for b.Loop() {
					var e Editor
					e.Paste(text)
					e.Line(70)
				}
			})
		}
	}
}

// BenchmarkEditorEdits is typing at the end of a long line, deleting, and
// a view that grows: the scroll position is reused between calls.
func BenchmarkEditorEdits(b *testing.B) {
	text := strings.Repeat("word ", 64<<10/5)
	b.Run("type/backspace", func(b *testing.B) {
		var e Editor
		e.Paste(text)
		e.Line(70)
		for b.Loop() {
			e.Key("x")
			e.Line(70)
			e.Key("backspace")
			e.Line(70)
		}
	})
	b.Run("grow view", func(b *testing.B) {
		var e Editor
		e.Paste(text)
		e.Line(70)
		for b.Loop() {
			e.Line(200)
			e.Line(70)
		}
	})
}
