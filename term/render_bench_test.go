package term

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

func BenchmarkDraw(b *testing.B) {
	for _, name := range []string{"unchanged", "one-cell", "full"} {
		b.Run(name, func(b *testing.B) {
			tm := &Term{width: 120, height: 40, out: bufio.NewWriter(io.Discard)}
			lines := make([]Line, tm.height)
			body := strings.Repeat("abc日", 20)
			for i := range lines {
				lines[i] = Line{{Text: "a", St: Style{Bold: true}}, {Text: body}}
			}
			if _, err := tm.draw(lines, 0); err != nil {
				b.Fatal(err)
			}
			var bg Color
			for b.Loop() {
				switch name {
				case "one-cell":
					lines[0][0].St.Bold = !lines[0][0].St.Bold
				case "full":
					bg ^= Idx(1)
				}
				if _, err := tm.draw(lines, bg); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
