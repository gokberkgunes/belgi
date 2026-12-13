# belgi

[![Go Reference](https://pkg.go.dev/badge/github.com/gokberkgunes/belgi.svg)](https://pkg.go.dev/github.com/gokberkgunes/belgi)

belgi is a small Go library for building terminal user interfaces on
Linux, with lf-style navigation. It gives you the terminal and a few
building blocks, and leaves the layout, key bindings and event loop to
your program. There is no framework and no widget tree: each frame is a
slice of styled lines that you build and hand to `Draw`.

## Features

- Raw mode and the alternate screen. Call `Close` to restore the terminal
  on exit. See [Quitting](#behavior) for signal handling.
- Incremental rendering: `Draw` writes only the cells that changed.
- Styled text: bold, dim, italic, underline, with 256-color and 24-bit
  colors.
- Key, resize, focus, paste, timeout and wake events from one `Next` call.
- Opt-in mouse presses, releases, wheel scrolling, drags and motion.
- Bracketed paste delivers up to 64 KiB as a single event. Check
  `Event.Lossy` before accepting text that must be exact.
- On a controlling terminal, editors and pagers run as foreground jobs
  so ctrl-c reaches them alone.
- Quit signals (SIGTERM, SIGHUP, SIGINT, SIGQUIT, SIGTSTP) arrive as
  events, so the program can save before it exits.
- No job control: a session never stops and never runs in the
  background, so the terminal can't be left raw.
- Unicode widths: combining marks, CJK and emoji measured glyph by glyph.
- Widgets: bordered one- and two-pane frames, a scrolling list cursor
  with vi keys, a one-line text editor, and helpers to clip, pad and wrap.
- Sixel images and terminal capability queries.

## Packages

| Package | What it does |
| --- | --- |
| [`term`](https://pkg.go.dev/github.com/gokberkgunes/belgi/term) | The terminal session: input events, drawing, styles, colors, signals, running commands, text widths. |
| [`widget`](https://pkg.go.dev/github.com/gokberkgunes/belgi/widget) | Layout and input on top of `term`: `Frame`, `Cursor`, `Editor`, `Fit`, `Clip`, `Spread`, `Wrap`. |

## Install

```sh
go get github.com/gokberkgunes/belgi@latest
```

belgi needs Go 1.26 or newer and a Linux terminal.

## Quick start

Open the terminal, draw a frame, and wait for a key:

```go
package main

import (
	"log"

	"github.com/gokberkgunes/belgi/term"
	"github.com/gokberkgunes/belgi/widget"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	screen, err := term.Open()
	if err != nil {
		return err
	}
	defer screen.Close()

	for {
		w, h := screen.Size()
		title := term.Text("hello", term.Style{Bold: true})
		body := []term.Line{term.Text("Press q to quit.", term.Plain)}
		if _, err := screen.Draw(widget.Frame(w, h, 0, title, body, nil, term.Plain), 0); err != nil {
			return err
		}

		ev, err := screen.Next(0)
		if err != nil {
			return err
		}
		switch {
		case ev.Kind == term.EventQuit:
			return nil
		case ev.Kind == term.EventKey && (ev.Text == "q" || ev.Text == "ctrl-c"):
			return nil
		}
	}
}
```

`Draw` takes the whole screen every time and sends only what changed, so
a program can simply redraw after each event.

## Examples

The snippets below assume an open `screen` with `defer screen.Close()`
as in the quick start. Each loop replaces the loop in `run`. Add imports
and application functions as needed.

### A scrolling list

`Cursor` keeps the selection and the scroll position. `Move` handles
`j`/`k`, the arrow keys, `g`/`G`, home/end, and `ctrl-d`/`ctrl-u` or page
up and down for half a page. `Visible` returns the rows to draw.

```go
items := []string{"alpha", "beta", "gamma"}
var cur widget.Cursor
selected := term.Style{FG: term.Idx(0), BG: term.Idx(4)}

for {
	w, h := screen.Size()
	rows := h - 2 // the frame's top and bottom border

	start, end := cur.Visible(len(items), rows)
	var lines []term.Line
	for i := start; i < end; i++ {
		st := term.Plain
		if i == cur.Index {
			st = selected
		}
		lines = append(lines, widget.Fit(term.Text(items[i], st), w-2))
	}
	title := term.Text("items", term.Style{Bold: true})
	if _, err := screen.Draw(widget.Frame(w, h, 0, title, lines, nil, term.Plain), 0); err != nil {
		return err
	}

	ev, err := screen.Next(0)
	if err != nil {
		return err
	}
	if ev.Kind == term.EventQuit {
		return nil
	}
	if ev.Kind != term.EventKey {
		continue
	}
	if cur.Move(ev.Text, len(items), rows) {
		continue
	}
	switch ev.Text {
	case "enter":
		// Leave the alternate screen before printing the result.
		// The deferred Close can safely run again.
		if err := screen.Close(); err != nil {
			return err
		}
		fmt.Println(items[cur.Index])
		return nil
	case "q", "ctrl-c":
		return nil
	}
}
```

### Mouse

Mouse reporting is off by default. Call `screen.Mouse(true)` once before
the event loop. While reporting is on, hold Shift while dragging to use
the terminal's own text selection.

To select a row with a left click and scroll with the wheel, add this
block before the key check in the list example above.

```go
if ev.Kind == term.EventMouse {
	switch ev.Text {
	case "left":
		row := start + ev.Y - 1 // row 0 is the top border
		if row >= start && row < end {
			cur.Index = row
		}
	case "wheel-up":
		cur.Move("up", len(items), rows)
	case "wheel-down":
		cur.Move("down", len(items), rows)
	}
	continue
}
```

Call `screen.Mouse(false)` to stop reports. While `Run`'s command has
the terminal, reporting is off; it comes back on after.

### Two panes

Give `Frame` a right pane and the width of the left one, as a file
manager shows a list next to a preview:

```go
w, h := screen.Size()
left := []term.Line{term.Text("notes.txt", term.Plain)}
right := []term.Line{term.Text("first line of notes.txt", term.Style{Dim: true})}
frame := widget.Frame(w, h, w/3, term.Text("files", term.Plain), left, right, term.Plain)
if _, err := screen.Draw(frame, 0); err != nil {
	return err
}
```

`Frame` returns nil when the terminal is too small to draw it.

### Text input

`Editor` is a one-line input. It handles left/right, home/end
(`ctrl-a`/`ctrl-e`), backspace, delete, `ctrl-u`, `ctrl-w` and `ctrl-k`,
and leaves enter, esc and tab to you. Show the terminal's own cursor
where `Line` says it is.

```go
var input widget.Editor
input.Limit = 256 // runes, 0 for no limit

for {
	w, h := screen.Size()
	text, col := input.Line(w - 8)
	prompt := append(term.Text("search: ", term.Style{Bold: true}), text...)
	screen.ShowCursor(h-1, 8+col)
	if _, err := screen.Draw(append(make([]term.Line, h-1), prompt), 0); err != nil {
		return err
	}

	ev, err := screen.Next(0)
	if err != nil {
		return err
	}
	switch {
	case ev.Kind == term.EventQuit, ev.Kind == term.EventKey && ev.Text == "ctrl-c":
		return nil
	case ev.Kind == term.EventPaste:
		input.Paste(ev.Text)
	case ev.Kind == term.EventKey && ev.Text == "enter":
		screen.HideCursor()
		return search(input.Text())
	case ev.Kind == term.EventKey && ev.Text == "esc":
		screen.HideCursor()
		return nil
	case ev.Kind == term.EventKey:
		input.Key(ev.Text)
	}
}
```

For passphrases, reject a lossy event before calling `Paste`. A false
return from `Paste` means the editor could only accept part of the text
or had to change it. Clear the field or block submission until the user clears it. Handle
`EventInvalid` too, since those bytes never reach the editor.

### Running an editor

`Run` hands the terminal to another program and takes it back when it
ends. On a controlling terminal, the editor runs as its own foreground
job, so ctrl-c reaches it alone. If the editor stops itself, as on
ctrl-z, `Run` resumes it at once. Without a controlling terminal, the
command shares the application's process group.

```go
editor := os.Getenv("EDITOR") // a single executable name or path
if editor == "" {
	editor = "vi"
}
cmd := exec.Command(editor, path)
cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
if err := screen.Run(cmd); err != nil {
	return err
}
// The next Draw repaints the whole screen.
```

### Background work

`Wake` is the one method that is safe to call from another goroutine. It
makes `Next` return `EventWake`, so the loop can redraw with the result.

```go
status := "Loading…"
results := make(chan string, 1)
go func() {
	results <- slowLookup()
	screen.Wake()
}()

for {
	if _, err := screen.Draw([]term.Line{term.Text(status, term.Plain)}, 0); err != nil {
		return err
	}
	ev, err := screen.Next(0)
	if err != nil {
		return err
	}
	switch ev.Kind {
	case term.EventQuit:
		return nil
	case term.EventKey:
		if ev.Text == "q" || ev.Text == "ctrl-c" {
			return nil
		}
	case term.EventWake:
		// Other goroutines can also wake the screen.
		select {
		case status = <-results:
		default:
		}
	}
}
```

`Next(d)` with a positive duration returns `EventTimeout` after `d`, for
a clock or a spinner.

### Styles and colors

```go
title := term.Line{
	{Text: "belgi ", St: term.Style{Bold: true, FG: term.Hex("#88c0d0")}},
	{Text: "ready", St: term.Style{Dim: true}},
}
footer := widget.Spread(term.Text("12 files", term.Plain), term.Text("3/12", term.Plain), w)
```

Colors are `term.Idx(n)` for the terminal's 256-color table (0 to 15
follow its theme), `term.RGB(r, g, b)` or `term.Hex("#rrggbb")` for 24-bit
color, and the zero `Color` for the terminal's default. The second
argument of `Draw` is the background for the whole screen.

## Events

`Next` returns one `term.Event`:

| Kind | Meaning |
| --- | --- |
| `EventKey` | A key. `Text` is the character, or a name: `enter`, `esc`, `tab`, `shift-tab`, `backspace`, `delete`, `up`, `down`, `left`, `right`, `home`, `end`, `pgup`, `pgdn`, `ctrl-a` to `ctrl-z`. |
| `EventMouse` | Zero-based column `X` and row `Y`. `Text` names the button (`left`, `middle`, `right`), release or drag (e.g. `release-left`, `drag-right`), `move`, or `wheel-up`, `wheel-down`, `wheel-left`, `wheel-right`. Modifiers come first in `ctrl-alt-shift-` order. |
| `EventPaste` | A bracketed paste in `Text` (up to 64 KiB). `Lossy` indicates invalid UTF-8, truncation or possible loss during handoff or queuing. |
| `EventResize` | The terminal changed size. `Size` already has the new size. |
| `EventFocusIn`, `EventFocusOut` | The terminal window gained or lost focus. |
| `EventTimeout` | The wait given to `Next` passed. |
| `EventWake` | Another goroutine called `Wake`. |
| `EventQuit` | A quit signal. `Text` names it, such as `SIGTERM`. |
| `EventInvalid` | Typed bytes that are not text (not UTF-8, NUL, C1 controls). They never arrive as characters. |
| `EventDeviceAttributes`, `EventCellSize` | Replies to `Probe`. |

## Behavior

- **Quitting.** The first quit signal arrives as `EventQuit`. A second one
  restores the terminal and exits with status 128 plus the signal number,
  in case the program is stuck. A quit signal during `Open` undoes the
  setup and returns `ErrInterrupted`.
- **No stopping.** A stopped program would leave the terminal raw, so a
  session never stops. The ctrl-z key is an ordinary key, and a SIGTSTP
  from outside is a quit signal. `Open` returns `ErrBackground` when the
  program runs in the background, as after `prog &`.
- **Errors while drawing.** After a failed `Draw`, the next one repaints
  everything. When a quit is pending and the terminal has stopped
  reading, `Draw` returns `ErrInterrupted` instead of blocking.
- **Esc.** A lone Escape is reported after 35 ms, since it can't be told
  from the start of an escape sequence sooner.
- **Pastes and handoffs.** When `Run` hands off the terminal, belgi drops
  keys it has buffered but has yet to deliver. Pastes are kept, and one that
  was open during the handoff is marked `Lossy`.
- **Widths.** Text is measured glyph by glyph: a character with its
  combining marks, CJK and common emoji as two cells. Emoji joined with
  U+200D, skin tones, flags and keycaps count as their parts, and
  terminals disagree on some of them.

See the [package documentation](https://pkg.go.dev/github.com/gokberkgunes/belgi)
for every function and the full details.

## Programs using belgi

- [yurt](https://github.com/gokberkgunes/yurt), a dotfile manager
- [gungen](https://github.com/gokberkgunes/gungen), a calendar and task manager
- `raf`, a PDF library manager
- `isim`, a batch file renamer

## Testing

```sh
go vet ./...
go test ./...
go test -race ./...
go test -run '^$' -bench=. -benchmem ./...
```

## License

GPL-3.0. See [LICENSE](LICENSE).
