package term

import (
	"runtime"
	"strings"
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

// RECHECK-2 A: a handoff can come while input is still unread: the key
// that triggers it (ctrl-z) is decoded before what follows it. Paste
// framing in that unread input must survive the handoff: an open paste,
// a partial start marker, or the rest of a marker after a lone Escape.
// Ordinary keys before them are dropped, as stale.
func TestHandoffKeepsPasteFraming(t *testing.T) {
	for _, c := range []struct {
		name          string
		before, after string
		want          []Event // after the handoff
	}{
		{"opener behind ctrl-z", "\x1a\x1b[200~abc", "q\x1b[201~",
			[]Event{{Kind: EventPaste, Text: "abcq", Lossy: true}}},
		// Nothing of a paste can be lost before its marker is whole.
		{"key and partial opener behind ctrl-z", "\x1aj\x1b[20", "0~q\x1b[201~",
			[]Event{{Kind: EventPaste, Text: "q"}}},
		{"complete paste and keys behind ctrl-z", "\x1aj\x1b[200~ab\x1b[201~k", "x",
			[]Event{{Kind: EventPaste, Text: "ab"}, key("x")}},
		{"plain keys behind ctrl-z", "\x1ajk", "x", []Event{key("x")}},
	} {
		tm, in := session(t)
		unix.Write(in, []byte(c.before))
		if ev, _ := tm.Next(time.Second); ev != key("ctrl-z") {
			t.Fatalf("%s: first event %+v", c.name, ev)
		}
		tm.interruptInput() // what Stop's handoff does
		unix.Write(in, []byte(c.after))
		if got := events(t, tm, 100*time.Millisecond); !equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// RECHECK-2 A, first case: a lone Escape timed out, the next bytes are
// the start of the rest of a paste marker, and then the handoff comes.
func TestHandoffKeepsLateOpener(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b"))
	if got := events(t, tm, 130*time.Millisecond); !equal(got, []Event{key("esc")}) {
		t.Fatalf("lone Escape gave %+v", got)
	}
	unix.Write(in, []byte("[20"))
	if got := events(t, tm, 120*time.Millisecond); len(got) != 0 {
		t.Fatalf("the held rest gave %+v", got)
	}
	tm.interruptInput()
	unix.Write(in, []byte("0~q\x1b[201~"))
	if got := events(t, tm, 100*time.Millisecond); !equal(got, []Event{{Kind: EventPaste, Text: "q"}}) {
		t.Fatalf("got %+v", got)
	}
}

// RECHECK-2 B: DiscardInput drops keys typed while the program was stuck,
// but must not break a paste: paste text and markers stay, whether the
// closer comes during the discard or after it, and the next real key
// still works.
func TestDiscardKeepsPaste(t *testing.T) {
	for _, c := range []struct {
		name           string
		before, during string
		after          string
		want           []Event
	}{
		{"paste open, closer after", "\x1b[200~abc", "", "q\x1b[201~k",
			[]Event{{Kind: EventPaste, Text: "abcq"}, key("k")}},
		{"paste open, closer during", "\x1b[200~abc", "def\x1b[201~xy", "k",
			[]Event{{Kind: EventPaste, Text: "abcdef"}, key("k")}},
		{"opener during", "", "zz\x1b[200~ab", "c\x1b[201~k",
			[]Event{{Kind: EventPaste, Text: "abc"}, key("k")}},
		{"only keys", "", "abc", "k", []Event{key("k")}},
	} {
		tm, in := session(t)
		unix.Write(in, []byte(c.before))
		if got := events(t, tm, 50*time.Millisecond); len(got) != 0 {
			t.Fatalf("%s: before: %+v", c.name, got)
		}
		unix.Write(in, []byte(c.during))
		if err := tm.DiscardInput(); err != nil {
			t.Fatalf("%s: DiscardInput: %v", c.name, err)
		}
		unix.Write(in, []byte(c.after))
		if got := events(t, tm, 100*time.Millisecond); !equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// RECHECK-3 3: the loss mark belongs to the paste that crossed the
// handoff. Complete pastes before it were whole, and say so.
func TestHandoffLossyPerPaste(t *testing.T) {
	tm, _ := session(t)
	tm.input = []byte(pasteOpener + "first" + pasteCloser + pasteOpener + "sec")
	tm.interruptInput()
	tm.input = append(tm.input, []byte("ond"+pasteCloser)...)
	a, _ := tm.Next(time.Second)
	b, _ := tm.Next(time.Second)
	if a != (Event{Kind: EventPaste, Text: "first"}) || b != (Event{Kind: EventPaste, Text: "second", Lossy: true}) {
		t.Fatalf("first=%+v second=%+v", a, b)
	}
	// Several complete pastes, then an open one, across two stops.
	tm, _ = session(t)
	tm.input = []byte("j" + pasteOpener + "a" + pasteCloser + "k" + pasteOpener + "b" + pasteCloser + pasteOpener + "c")
	tm.interruptInput()
	tm.input = append(tm.input, 'd')
	tm.interruptInput()
	tm.input = append(tm.input, []byte("e"+pasteCloser+"x")...)
	want := []Event{{Kind: EventPaste, Text: "a"}, {Kind: EventPaste, Text: "b"},
		{Kind: EventPaste, Text: "cde", Lossy: true}, key("x")}
	if got := events(t, tm, 50*time.Millisecond); !equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// RECHECK-3 4: DiscardInput works on a large paste in time and memory in
// proportion to it, keeps at most the 64 KiB a paste holds, and still
// delivers it capped and marked lossy, with the next key after it.
func TestDiscardLargePasteScales(t *testing.T) {
	alloc := map[int]uint64{}
	for _, kib := range []int{256, 512, 1024, 2048} {
		tm, w := session(t)
		data := []byte(pasteOpener + strings.Repeat("a", kib<<10) + pasteCloser + "k")
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		done := make(chan error, 1)
		go func() { _, err := unix.Write(w, data); done <- err }()
		if err := tm.DiscardInput(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		alloc[kib] = after.TotalAlloc - before.TotalAlloc
		if held := len(tm.input) + len(tm.paste); held > 64<<10+len(pasteCloser) {
			t.Errorf("%d KiB: %d bytes held while discarding", kib, held)
		}
		ev, _ := tm.Next(time.Second)
		if ev.Kind != EventPaste || len(ev.Text) != 64<<10 || !ev.Lossy {
			t.Fatalf("%d KiB: got kind %v, %d bytes, lossy %v", kib, ev.Kind, len(ev.Text), ev.Lossy)
		}
		// The k came after the closer, during the discard: a key typed
		// while stuck, so it is dropped. A key now still works.
		unix.Write(w, []byte("x"))
		if got := events(t, tm, 50*time.Millisecond); !equal(got, []Event{key("x")}) {
			t.Fatalf("%d KiB: after the paste: %+v", kib, got)
		}
	}
	// Doubling the paste must not quadruple the work: allow 3x per step.
	for _, kib := range []int{512, 1024, 2048} {
		if ratio := float64(alloc[kib]) / float64(max(alloc[kib/2], 1)); ratio > 3 {
			t.Errorf("%d KiB allocated %.1fx what %d KiB did (%d vs %d bytes)", kib, ratio, kib/2, alloc[kib], alloc[kib/2])
		}
	}
	if alloc[2048] > 32<<20 {
		t.Errorf("a 2 MiB paste allocated %d MiB while discarding", alloc[2048]>>20)
	}
}

// Completed pastes waiting to be reported are capped: past 16, the rest
// are dropped, and the last one kept says something was lost.
func TestReadyPastesBounded(t *testing.T) {
	tm, _ := session(t)
	tm.input = []byte(strings.Repeat(pasteOpener+"p"+pasteCloser, 20))
	tm.interruptInput()
	got := events(t, tm, 50*time.Millisecond)
	if len(got) != 16 || got[14].Lossy || !got[15].Lossy {
		t.Fatalf("got %d events, last two %+v", len(got), got[len(got)-2:])
	}
}
