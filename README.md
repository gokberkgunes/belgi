# belgi

A Go library for building terminal interfaces with lf-style navigation. It
targets Linux terminals.

- `github.com/gokberkgunes/belgi/term` handles raw mode, keys, bracketed paste, focus, resize,
  terminal handoff, and incremental drawing of styled text. It also exposes
  terminal capability queries and a way to place encoded sixel images.
- `github.com/gokberkgunes/belgi/widget` provides styled line layout, one- and two-pane
  frames, and a scrolling list cursor. Applications choose their own layouts,
  bindings, and event loops.

## Minimal program

```go
package main

import (
	"log"

	"github.com/gokberkgunes/belgi/term"
	"github.com/gokberkgunes/belgi/widget"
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
		if _, err := screen.Draw(widget.Frame(width, height, 0, title, body, nil, term.Plain), 0); err != nil {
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
the interval to render. For an external editor, run it with
`screen.Run(cmd)`, with the command's standard streams connected to the
terminal (see "Signals and other programs" below).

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

To run another program on the terminal, such as an editor, use
`screen.Run(cmd)`. It runs the command as its own foreground job, as a
shell does: ctrl-c and ctrl-\ reach the command alone, ctrl-z stops the
command and this program together so the shell gets the terminal, and
`fg` resumes both. SIGTERM and SIGHUP sent to this program still count as
quits, and a forced exit then leaves the terminal alone, since the
command owns it. When the command ends, `Run` restores the terminal
settings from before it, also after a crash and without a controlling
terminal. It takes the terminal back only from the command's group or a
group that has ended: if another live job has taken it, `Run` leaves
that job the terminal and its settings, and waits, stopped, until `fg`
gives the terminal back. The same holds before the command starts: while
another job has the terminal, `Run` changes no settings and starts
nothing. Checking the foreground group and changing it
are two system calls, so a job that takes the terminal between them can
still lose it.

`Suspend(fn)` is for anything else done while the terminal is handed
back. It does the same for ctrl-z, and drops ctrl-c and ctrl-\ while fn
runs, but a program fn starts shares this program's process group. A
ctrl-c that kills it just as fn returns can then still be counted as a
quit. `Run` doesn't have that race.

## Output errors

After `Draw` fails, the next `Draw` repaints the whole screen. Once a quit
signal is pending, a `Draw` that would wait for a terminal that has
stopped reading returns `ErrInterrupted`, so the program can close. When
the terminal can't take any output at all, restoring its settings still
works, but clearing the screen is best effort. A forced exit (the second
quit signal) waits up to 200 ms for a frame being drawn, then writes its
reset anyway, starting with CAN, which ends an escape sequence the frame
left half written; on a terminal that ignores CAN, a stray character may
remain. The same goes for the reset when another program is handed the
terminal: a terminal that isn't reading doesn't stop the handoff.

## Input

Typed bytes that are not text arrive as `EventInvalid`, not as
characters, so they can't silently change what is typed: bytes that are
not UTF-8, NUL and C1 controls. A valid U+FFFD is an ordinary key.

A paste arrives whole as one `EventPaste`, and nothing in it is ever
taken for keys. Once its start marker has come, everything up to its end
marker is the paste, however slow the link and even if another program
takes the terminal meanwhile. `Lossy` marks a paste that lost something:
bytes that were not UTF-8, text past 64 KiB, or a handoff in the middle.
A terminal that never sends the end marker leaves the program waiting,
with typed keys going into the paste; quit signals still end it. That is
the price of never running pasted text as commands.

Keys read but not yet reported when another program takes the terminal
(`Stop`, `Suspend`), or when `DiscardInput` drops what was typed during a
stall, are dropped as stale, but paste text and markers among them are
kept. So a paste survives a handoff or a discard, and none of its text
becomes keys. A paste that is open across a handoff is marked `Lossy`,
since the other program may have read part of it; pastes that were
already complete are not. Up to 16 pastes completed while keys are
dropped wait for `Next`; past that, the rest are dropped and the last
one kept is marked `Lossy`. Each paste is read once and holds at most
64 KiB, however long it is.

A start marker split over two writes is held as long as it takes: from
its second byte (`\e[`) on, nothing is reported until the next byte says
whether it is a paste. Alt+[ therefore comes out only with the next key.
A lone Escape can't be told from the Esc key, so it comes after 35 ms;
if the rest of a start marker follows it, at any delay, the rest still
starts a paste, so its text doesn't run as keys.
`Editor.Paste` reports whether the text went in unchanged, so a passphrase
prompt can refuse anything else.

When a background task finishes, call `screen.Wake()` from its goroutine:
`Next` returns `EventWake`, and the loop redraws. `Wake` is the only method
that is safe to call from another goroutine. For text, `Clip` fits a line
and marks a cut with "…", and `Wrap` breaks a string into lines at spaces.

For text input, feed keys and pastes to a `widget.Editor`. `Line` returns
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
