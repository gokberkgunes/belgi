package term

import (
	"runtime"
	"slices"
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

// Check each split, with a long pause per marker to catch old timeouts.
func TestPasteSplits(t *testing.T) {
	const open, close = "\x1b[200~", "\x1b[201~"
	for i := 1; i < len(open); i++ {
		tm, in := session(t)
		pause := 80 * time.Millisecond
		if i == 1 {
			pause = 2200 * time.Millisecond
		}
		unix.Write(in, []byte(open[:i]))
		first := events(t, tm, pause)
		var want []Event
		if i == 1 {
			want = []Event{key("esc")}
		}
		if !slices.Equal(first, want) {
			t.Fatalf("opener split at %d: %+v", i, first)
		}
		unix.Write(in, []byte(open[i:]+"q"+close))
		if got := events(t, tm, 10*time.Millisecond); !slices.Equal(got, []Event{{Kind: EventPaste, Text: "q"}}) {
			t.Fatalf("opener split at %d: %+v", i, got)
		}
	}
	for i := 0; i < len(close); i++ {
		tm, in := session(t)
		unix.Write(in, []byte(open+"abc"+close[:i]))
		pause := 50 * time.Millisecond
		if i == 0 {
			pause = 1200 * time.Millisecond
		}
		if got := events(t, tm, pause); len(got) != 0 {
			t.Fatalf("premature paste at %d: %+v", i, got)
		}
		tail, text := close[i:]+"j", "abc"
		if i == 0 {
			tail = "\x15q" + tail
			text += "\x15q"
		}
		unix.Write(in, []byte(tail))
		if got := events(t, tm, 10*time.Millisecond); !slices.Equal(got, []Event{{Kind: EventPaste, Text: text}, key("j")}) {
			t.Fatalf("closer split at %d: %+v", i, got)
		}
	}
}

func TestPartialPasteHandoff(t *testing.T) {
	for _, c := range []struct {
		before, after string
		want          Event
	}{
		{"\x1b[200~abc", "q\x1b[201~", Event{Kind: EventPaste, Text: "abcq", Lossy: true}},
		{"\x1b[20", "0~q\x1b[201~", Event{Kind: EventPaste, Text: "q"}},
	} {
		tm, in := session(t)
		unix.Write(in, []byte(c.before))
		if got := events(t, tm, 80*time.Millisecond); len(got) != 0 {
			t.Fatalf("%q: unexpected %+v", c.before, got)
		}
		tm.interruptInput()
		unix.Write(in, []byte(c.after+"j"))
		if got := events(t, tm, 10*time.Millisecond); !slices.Equal(got, []Event{c.want, key("j")}) {
			t.Fatalf("%q: %+v", c.before, got)
		}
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
	if want := []Event{key("esc"), key("["), key("x")}; !slices.Equal(all, want) {
		t.Fatalf("Alt+[ then x: got %+v, want %+v", all, want)
	}
	unix.Write(in, []byte("\x1b"))
	first = events(t, tm, 100*time.Millisecond)
	unix.Write(in, []byte("["))
	first = append(first, events(t, tm, 100*time.Millisecond)...)
	unix.Write(in, []byte("a"))
	all = append(first, events(t, tm, 100*time.Millisecond)...)
	if want := []Event{key("esc"), key("["), key("a")}; !slices.Equal(all, want) {
		t.Fatalf("Escape, [, a: got %+v, want %+v", all, want)
	}
}

// A handoff can come while input is still unread: the key that
// triggers it (ctrl-z here, as an app might bind it) is decoded before
// what follows it. Paste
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
		tm.interruptInput() // what Run's handoff does
		unix.Write(in, []byte(c.after))
		if got := events(t, tm, 100*time.Millisecond); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// A lone Escape timed out, the next bytes are
// the start of the rest of a paste marker, and then the handoff comes.
func TestHandoffKeepsLateOpener(t *testing.T) {
	tm, in := session(t)
	unix.Write(in, []byte("\x1b"))
	if got := events(t, tm, 130*time.Millisecond); !slices.Equal(got, []Event{key("esc")}) {
		t.Fatalf("lone Escape gave %+v", got)
	}
	unix.Write(in, []byte("[20"))
	if got := events(t, tm, 120*time.Millisecond); len(got) != 0 {
		t.Fatalf("the held rest gave %+v", got)
	}
	tm.interruptInput()
	unix.Write(in, []byte("0~q\x1b[201~"))
	if got := events(t, tm, 100*time.Millisecond); !slices.Equal(got, []Event{{Kind: EventPaste, Text: "q"}}) {
		t.Fatalf("got %+v", got)
	}
}

// DiscardInput drops keys typed while the program was stuck,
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
		if got := events(t, tm, 100*time.Millisecond); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestHandoffLossyPerPaste(t *testing.T) {
	// Several complete pastes, then an open one, across two stops.
	tm, _ := session(t)
	tm.input = []byte("j" + pasteOpener + "a" + pasteCloser + "k" + pasteOpener + "b" + pasteCloser + pasteOpener + "c")
	tm.interruptInput()
	tm.input = append(tm.input, 'd')
	tm.interruptInput()
	tm.input = append(tm.input, []byte("e"+pasteCloser+"x")...)
	want := []Event{{Kind: EventPaste, Text: "a"}, {Kind: EventPaste, Text: "b"},
		{Kind: EventPaste, Text: "cde", Lossy: true}, key("x")}
	if got := events(t, tm, 50*time.Millisecond); !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

// DiscardInput works on a large paste in time and memory in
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
		if got := events(t, tm, 50*time.Millisecond); !slices.Equal(got, []Event{key("x")}) {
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
		t.Fatalf("got %d events, last two %+v", len(got), got[max(0, len(got)-2):])
	}
}
