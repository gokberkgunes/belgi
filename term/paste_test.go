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

// RECHECK 2 and 3: the paste opener can come in two writes, any time
// apart. Split after two or more bytes, nothing comes until it is whole,
// and then exactly one paste: no Escape that would close a prompt, and no
// key. Split after the lone Escape, that Escape can't be told from the
// Esc key and comes after 35 ms; the rest must still be a paste. Pauses
// fall on both sides of the old timers (35 ms, 1 s, 2 s).
func TestPasteOpenerSplitAnyDelay(t *testing.T) {
	const opener = "\x1b[200~"
	for _, pause := range []time.Duration{100 * time.Millisecond, 1100 * time.Millisecond, 2300 * time.Millisecond} {
		for i := 1; i < len(opener); i++ {
			tm, in := session(t)
			unix.Write(in, []byte(opener[:i]))
			first := events(t, tm, pause) // reading all along, as an app does
			unix.Write(in, []byte(opener[i:]+"q\x1b[201~"))
			all := append(first, events(t, tm, 100*time.Millisecond)...)
			want := []Event{{Kind: EventPaste, Text: "q"}}
			if i == 1 {
				want = append([]Event{key("esc")}, want...)
			}
			if !equal(all, want) {
				t.Fatalf("split at %q, pause %v: got %+v, want %+v", opener[:i], pause, all, want)
			}
		}
	}
}

func equal(a, b []Event) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// RECHECK 2 and 4: a paste ends only at its end marker. A pause inside the
// payload, or inside the closer, any length, doesn't end it early or make
// its rest keys; the key after the closer is a key.
func TestPasteWaitsForCloser(t *testing.T) {
	const closer = "\x1b[201~"
	for _, pause := range []time.Duration{100 * time.Millisecond, 1300 * time.Millisecond} {
		for i := 0; i < len(closer); i++ {
			tm, in := session(t)
			unix.Write(in, []byte("\x1b[200~abc"+closer[:i]))
			first := events(t, tm, pause) // reading all along, as an app does
			unix.Write(in, []byte(closer[i:]+"q"))
			all := append(first, events(t, tm, 100*time.Millisecond)...)
			want := []Event{{Kind: EventPaste, Text: "abc"}, key("q")}
			if !equal(all, want) {
				t.Fatalf("closer split at %q, pause %v: got %+v, want %+v", closer[:i], pause, all, want)
			}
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

// A paste whose closer doesn't come keeps waiting for it: everything
// until the closer is paste text, so none of it runs as keys.
func TestPasteMissingCloserWaits(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b[200~abc"))
	if evs := events(t, tm, 1500*time.Millisecond); len(evs) != 0 {
		t.Fatalf("a paste without its closer gave %+v", evs)
	}
	unix.Write(in, []byte("\x15q\x1b[201~j"))
	evs := events(t, tm, 100*time.Millisecond)
	want := []Event{{Kind: EventPaste, Text: "abc\x15q"}, key("j")}
	if !equal(evs, want) {
		t.Fatalf("got %+v, want %+v", evs, want)
	}
}

// RECHECK 2: a partial opener held when another program takes the
// terminal (Stop, Suspend) is still recognized when its rest comes.
func TestPartialOpenerSurvivesHandoff(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b[20"))
	if evs := events(t, tm, 150*time.Millisecond); len(evs) != 0 {
		t.Fatalf("a partial opener gave %+v", evs)
	}
	tm.interruptInput()
	unix.Write(in, []byte("0~q\x1b[201~"))
	evs := events(t, tm, 100*time.Millisecond)
	if !equal(evs, []Event{{Kind: EventPaste, Text: "q"}}) {
		t.Fatalf("got %+v", evs)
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

// A held partial opener that turns out to be something else comes out as
// it would have: Alt+[ then x is Escape, [, x. After a lone Escape, a [
// waits to see if a paste follows; another key lets it through.
func TestHeldOpenerThatIsNoPaste(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b["))
	first := events(t, tm, 100*time.Millisecond)
	unix.Write(in, []byte("x"))
	all := append(first, events(t, tm, 100*time.Millisecond)...)
	if want := []Event{key("esc"), key("["), key("x")}; !equal(all, want) {
		t.Fatalf("Alt+[ then x: got %+v, want %+v", all, want)
	}
	unix.Write(in, []byte("\x1b"))
	first = events(t, tm, 100*time.Millisecond)
	unix.Write(in, []byte("["))
	first = append(first, events(t, tm, 100*time.Millisecond)...)
	unix.Write(in, []byte("a"))
	all = append(first, events(t, tm, 100*time.Millisecond)...)
	if want := []Event{key("esc"), key("["), key("a")}; !equal(all, want) {
		t.Fatalf("Escape, [, a: got %+v, want %+v", all, want)
	}
}
