package term

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// events reads until Next times out, and returns what came.
func events(t *testing.T, tm *Term, wait time.Duration) []Event {
	t.Helper()
	var got []Event
	for {
		ev, err := tm.Next(wait)
		if err != nil {
			t.Fatal(err)
		}
		if ev.Kind == EventTimeout {
			return got
		}
		got = append(got, ev)
	}
}

// noKey fails if q, the paste's sentinel, came as a key.
func noKey(t *testing.T, what string, evs []Event) {
	t.Helper()
	for _, ev := range evs {
		if ev.Kind == EventKey && ev.Text != "esc" {
			t.Fatalf("%s: pasted text came as the key %q (all: %+v)", what, ev.Text, evs)
		}
	}
}

// H2: the terminal can send the paste opener in two writes, far enough
// apart that the first part times out as Escape. The rest must still
// start a paste, so pasted text never runs as keys.
func TestPasteOpenerSplitByDelay(t *testing.T) {
	const opener = "\x1b[200~"
	for i := 1; i < len(opener); i++ {
		tm, in := session(t)
		unix.Write(in, []byte(opener[:i]))
		first := events(t, tm, 100*time.Millisecond)
		time.Sleep(150 * time.Millisecond)
		unix.Write(in, []byte(opener[i:]+"q\x1b[201~"))
		rest := events(t, tm, 100*time.Millisecond)
		all := append(first, rest...)
		noKey(t, "split at "+opener[:i], all)
		if n := len(rest); n == 0 || rest[n-1] != (Event{Kind: EventPaste, Text: "q"}) {
			t.Fatalf("split at %q: want the paste q, got %+v", opener[:i], all)
		}
		unix.Write(in, []byte("j"))
		if evs := events(t, tm, 100*time.Millisecond); len(evs) != 1 || evs[0] != key("j") {
			t.Fatalf("split at %q: a key after the paste gave %+v", opener[:i], evs)
		}
	}
}

// A closer split across writes ends the paste once it is whole.
func TestPasteCloserSplitByDelay(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b[200~q\x1b[20"))
	first := events(t, tm, 100*time.Millisecond)
	time.Sleep(150 * time.Millisecond)
	unix.Write(in, []byte("1~j"))
	all := append(first, events(t, tm, 100*time.Millisecond)...)
	if len(all) != 2 || all[0] != (Event{Kind: EventPaste, Text: "q"}) || all[1] != key("j") {
		t.Fatalf("got %+v", all)
	}
}

// H2: a handoff (Suspend or Stop) in the middle of a paste must not turn
// the rest of it into keys. Part of it may have gone to the other
// program, so it ends as a lossy paste.
func TestPasteInterruptedByHandoff(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b[200~abc"))
	noKey(t, "before the handoff", events(t, tm, 100*time.Millisecond))
	tm.interruptInput() // what leave does
	unix.Write(in, []byte("q\x1b[201~j"))
	evs := events(t, tm, 100*time.Millisecond)
	if len(evs) != 2 || evs[0] != (Event{Kind: EventPaste, Text: "abcq", Lossy: true}) || evs[1] != key("j") {
		t.Fatalf("got %+v", evs)
	}
}

// A paste whose closer never comes ends after a quiet second as a lossy
// paste, so it can't swallow every later key.
func TestPasteMissingCloser(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b[200~abc"))
	start := time.Now()
	ev, err := tm.Next(5 * time.Second)
	if err != nil || ev != (Event{Kind: EventPaste, Text: "abc", Lossy: true}) {
		t.Fatalf("got %+v, %v", ev, err)
	}
	if d := time.Since(start); d < pasteQuiet || d > pasteQuiet+time.Second {
		t.Fatalf("ended after %v", d)
	}
	unix.Write(in, []byte("j"))
	if evs := events(t, tm, 100*time.Millisecond); len(evs) != 1 || evs[0] != key("j") {
		t.Fatalf("a key after the lost paste gave %+v", evs)
	}
}

// Escape alone, and Alt+j, are unchanged: Escape comes at once, without
// waiting for the late-opener window.
func TestEscapeUnchanged(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b"))
	start := time.Now()
	if ev, _ := tm.Next(time.Second); ev != key("esc") || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("Escape gave %+v after %v", ev, time.Since(start))
	}
	unix.Write(in, []byte("\x1bj"))
	if evs := events(t, tm, 100*time.Millisecond); len(evs) != 2 || evs[0] != key("esc") || evs[1] != key("j") {
		t.Fatalf("Alt+j gave %+v", evs)
	}
}
