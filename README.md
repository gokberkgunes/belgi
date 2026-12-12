# belgi

A Go library for building terminal interfaces with lf-style navigation. It
targets Linux terminals.

- `github.com/gokberkgunes/belgi/term` handles raw mode, keys, bracketed paste, focus, resize,
  terminal handoff, and incremental drawing of styled text. It also exposes
  terminal capability queries and a way to place encoded sixel images.
- `github.com/gokberkgunes/belgi` provides styled line layout, one- and two-pane
  frames, and a scrolling list cursor. Applications choose their own layouts,
  bindings, and event loops.

## Minimal program

```go
package main

import (
	"log"

	"github.com/gokberkgunes/belgi"
	"github.com/gokberkgunes/belgi/term"
)

func run() error {
	screen, err := term.Open()
	if err != nil {
		return err
	}
	defer screen.Close()

	for {
		width, height := screen.Size()
		title := term.Text("belgi", term.Style{Bold: true})
		body := []term.Line{term.Text("Press q to quit.", term.Plain)}
		if _, err := screen.Draw(belgi.Frame(width, height, 0, title, body, nil, term.Plain), 0); err != nil {
			return err
		}
		event, err := screen.Next(0)
		if err != nil {
			return err
		}
		if event.Kind == term.EventKey && (event.Text == "q" || event.Text == "ctrl-c") {
			return nil
		}
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
```

For a list, use `Cursor.Move` to handle navigation and `Cursor.Visible` to get
the interval to render. For an external editor, run it through
`screen.Suspend(cmd.Run)` with the command's standard streams connected to
the terminal.

## Signals and other programs

Bind "ctrl-z" to `screen.Stop()` to return to the shell; a SIGTSTP from
outside arrives as the same key. If the shell resumes the program without
giving it the terminal (`bg`, or a bare `kill -CONT`), it stops again
rather than take the terminal from the shell.

SIGTERM, SIGHUP, SIGINT and SIGQUIT make `Next` return `EventQuit`, so the
program can save and close. A second one restores the terminal and exits
with status 128 plus the signal number, in case the program is stuck.
Signals are watched from the start of `Open`: a quit signal while it is
still setting up makes it undo what it did and return `ErrInterrupted`.
Once `Close` begins, quit signals are ignored. Unix merges signals of one
kind that arrive close together, so count on a first and a second quit,
not on the exact number.

While `Suspend` runs another program, the keyboard's signals are that
program's, as in a shell: ctrl-z stops both, and ctrl-c and ctrl-\ reach
only the other program. SIGTERM and SIGHUP still count as quits, and a
forced exit then leaves the terminal alone, since the other program
owns it.

## Output errors

After `Draw` fails, the next `Draw` repaints the whole screen. Once a quit
signal is pending, a `Draw` that would wait for a terminal that has
stopped reading returns `ErrInterrupted`, so the program can close. When
the terminal can't take any output at all, restoring its settings still
works, but clearing the screen is best effort.

## Input

Bytes that are not UTF-8 arrive as `EventInvalid`, not as characters, so
they can't silently change what is typed; a valid U+FFFD is an ordinary
key. A paste arrives whole as `EventPaste`, even when the terminal splits
its markers over a slow link or a handoff interrupts it, so pasted text is
never taken for keys. `Lossy` marks a paste that lost something: bytes
that were not UTF-8, text past 64 KiB, a paste interrupted by a handoff,
or one whose end marker never came (it ends after a quiet second).
`Editor.Paste` reports whether the text went in unchanged, so a passphrase
prompt can refuse anything else.

When a background task finishes, call `screen.Wake()` from its goroutine:
`Next` returns `EventWake`, and the loop redraws. `Wake` is the only method
that is safe to call from another goroutine. For text, `Clip` fits a line
and marks a cut with "…", and `Wrap` breaks a string into lines at spaces.

For text input, feed keys and pastes to a `belgi.Editor`. `Line` returns
the visible text and the cursor's column; pass that position to
`screen.ShowCursor` so the terminal draws its own cursor there.

## Characters and widths

belgi measures text glyph by glyph: a character with the combining marks
after it (such as e and an accent), or a character followed by the emoji
presentation selector U+FE0F. CJK and the common emoji are two cells wide.
The editor's cursor, backspace, `Cut`, `Wrap` and `Width` all use these
rules. Some sequences a reader sees as one character are treated as their
parts: an emoji with a skin-tone modifier (backspace on 👍🏽 leaves 👍),
emoji joined with U+200D, flags and keycaps. Terminals also disagree on
the width of some of these, so no table can match every terminal.

The terminal renderer and width tables are based on the code shared by yurt
and raf. Run `go test ./...` to check the library.
