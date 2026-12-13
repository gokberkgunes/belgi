// Package widget provides layout and navigation primitives for terminal UIs.
package widget

import (
	"strings"

	"github.com/gokberkgunes/belgi/term"
)

// Width returns the display width of a styled line in terminal cells.
func Width(line term.Line) int {
	n := 0
	for _, seg := range line {
		n += term.Width(seg.Text)
	}
	return n
}

// Fit clips or pads line to width cells without splitting a wide rune.
func Fit(line term.Line, width int) term.Line {
	if width <= 0 {
		return nil
	}
	var out term.Line
	remaining := width
	for _, seg := range line {
		seg.Text = term.Clean(seg.Text)
		w := term.Width(seg.Text)
		clipped := w > remaining
		if clipped {
			seg.Text = term.Cut(seg.Text, remaining)
			w = term.Width(seg.Text)
		}
		if seg.Text != "" {
			out = append(out, seg)
			remaining -= w
		}
		if clipped {
			break
		}
	}
	if remaining > 0 {
		out = append(out, term.Seg{Text: strings.Repeat(" ", remaining)})
	}
	return out
}

// Clip fits line to width cells like Fit, but ends a cut line with "…" in
// the style of the text it replaces.
func Clip(line term.Line, width int) term.Line {
	if width <= 0 || Width(line) <= width {
		return Fit(line, width)
	}
	var out term.Line
	remaining := width - 1
	for _, seg := range line {
		seg.Text = term.Clean(seg.Text)
		if w := term.Width(seg.Text); w <= remaining {
			out = append(out, seg)
			remaining -= w
			continue
		}
		seg.Text = term.Cut(seg.Text, remaining)
		remaining -= term.Width(seg.Text)
		// A wide rune that did not fit leaves a cell before the ellipsis.
		seg.Text += strings.Repeat(" ", remaining) + "…"
		return append(out, seg)
	}
	return out // not reached: the line is wider than width
}

// Wrap breaks text into lines of at most width cells, at spaces where it
// can. Runs of spaces collapse, and a word longer than a line is split
// between characters. A character wider than a whole line (a two-cell
// character when width is 1) becomes "?", as Clean does with what it
// can't show, so that no line is wider than width.
func Wrap(text string, width int) []string {
	if width < 1 {
		return nil
	}
	var out []string
	var line strings.Builder
	lineWidth := 0
	end := func() {
		out = append(out, line.String())
		line.Reset()
		lineWidth = 0
	}
	for _, word := range strings.Fields(term.Clean(text)) {
		if w := term.Width(word); w <= width {
			switch {
			case line.Len() == 0:
			case lineWidth+1+w <= width:
				line.WriteByte(' ')
				lineWidth++
			default:
				end()
			}
			line.WriteString(word)
			lineWidth += w
			continue
		}
		// A word longer than a line: split it, one glyph at a time.
		if line.Len() > 0 {
			end()
		}
		for i := 0; i < len(word); {
			size, w := term.NextGlyph(word[i:])
			glyph := word[i : i+size]
			i += size
			if w > width {
				glyph, w = "?", 1
			}
			if lineWidth+w > width {
				end()
			}
			line.WriteString(glyph)
			lineWidth += w
		}
	}
	if line.Len() > 0 {
		end()
	}
	return out
}

// Spread left- and right-aligns two lines in width cells with a space
// between them. When space is tight, it gives priority to the right line.
func Spread(left, right term.Line, width int) term.Line {
	rightWidth := Width(right)
	if rightWidth >= width {
		return Fit(right, width)
	}
	if rightWidth == 0 {
		return Fit(left, width)
	}
	line := Fit(left, width-rightWidth-1)
	line = append(line, term.Seg{Text: " "})
	return append(line, right...)
}

// Frame draws a bordered box with a styled title and one or two panes.
// A nil right pane uses the full inner width. Otherwise leftWidth sets the
// width of the left pane. If the frame is too small to draw, Frame returns nil.
func Frame(width, height, leftWidth int, title term.Line, left, right []term.Line, border term.Style) []term.Line {
	if height < 3 || width < 3 || right != nil && width < 5 {
		return nil
	}

	leftInner := width - 2
	rightInner := 0
	topDivider, bottomDivider := "", ""
	if right != nil {
		leftInner = min(max(leftWidth, 1), width-4)
		rightInner = width - 3 - leftInner
		topDivider, bottomDivider = "┬", "┴"
	}
	bar := func(n int) string { return strings.Repeat("─", n) }
	lines := make([]term.Line, height)
	lines[0] = term.Text("┌", border)
	if len(title) > 0 && leftInner > 2 {
		label := append(append(term.Line{{Text: " "}}, title...), term.Seg{Text: " "})
		labelWidth := min(Width(label), leftInner-1)
		lines[0] = append(lines[0], Fit(label, labelWidth)...)
		lines[0] = append(lines[0], term.Seg{Text: bar(leftInner - labelWidth), St: border})
	} else {
		lines[0] = append(lines[0], term.Seg{Text: bar(leftInner), St: border})
	}
	lines[0] = append(lines[0], term.Seg{Text: topDivider + bar(rightInner) + "┐", St: border})
	edge := term.Seg{Text: "│", St: border}
	for i := 0; i < height-2; i++ {
		line := append(term.Line{edge}, Fit(lineAt(left, i), leftInner)...)
		line = append(line, edge)
		if right != nil {
			line = append(line, Fit(lineAt(right, i), rightInner)...)
			line = append(line, edge)
		}
		lines[i+1] = line
	}
	lines[height-1] = term.Text("└"+bar(leftInner)+bottomDivider+bar(rightInner)+"┘", border)
	return lines
}

func lineAt(lines []term.Line, i int) term.Line {
	if i < len(lines) {
		return lines[i]
	}
	return nil
}
