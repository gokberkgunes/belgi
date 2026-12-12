package term

import (
	"math/rand/v2"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// session is an active Term reading from a pipe instead of a terminal.
func session(t *testing.T) (*Term, int) {
	t.Helper()
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	w, err := newWaker()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(p[0]); unix.Close(p[1]); w.close() })
	return &Term{in: p[0], old: &term.State{}, waker: w}, p[1]
}

func TestWakeInterruptsNext(t *testing.T) {
	tm, _ := session(t)
	go func() {
		time.Sleep(20 * time.Millisecond)
		tm.Wake()
	}()
	start := time.Now()
	ev, err := tm.Next(5 * time.Second)
	if err != nil || ev.Kind != EventWake {
		t.Fatalf("Next = %+v, %v; want EventWake", ev, err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("wake took %v", d)
	}
}

func TestWakesCollapse(t *testing.T) {
	tm, in := session(t)
	tm.Wake()
	tm.Wake()
	if ev, _ := tm.Next(time.Second); ev.Kind != EventWake {
		t.Fatalf("first Next = %+v, want EventWake", ev)
	}
	if ev, _ := tm.Next(30 * time.Millisecond); ev.Kind != EventTimeout {
		t.Fatalf("second Next = %+v, want EventTimeout", ev)
	}
	unix.Write(in, []byte("q"))
	tm.Wake()
	got := map[EventKind]bool{}
	for range 2 {
		ev, _ := tm.Next(time.Second)
		got[ev.Kind] = true
	}
	if !got[EventKey] || !got[EventWake] {
		t.Fatalf("a key and a wake should both arrive: %v", got)
	}
}

func TestWakeAfterCloseIsHarmless(t *testing.T) {
	w, err := newWaker()
	if err != nil {
		t.Fatal(err)
	}
	tm := &Term{waker: w}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	tm.Wake()
	(&Term{}).Wake()
}

func TestResizeAndWakeBothArrive(t *testing.T) {
	tm, _ := session(t)
	signals := make(chan os.Signal, 1)
	go tm.watch(signals)
	defer close(signals)
	signals <- unix.SIGWINCH
	tm.Wake()
	got := map[EventKind]bool{}
	for range 2 {
		ev, err := tm.Next(time.Second)
		if err != nil {
			t.Fatal(err)
		}
		got[ev.Kind] = true
	}
	if !got[EventResize] || !got[EventWake] {
		t.Fatalf("want a resize and a wake, got %v", got)
	}
	if ev, _ := tm.Next(30 * time.Millisecond); ev.Kind != EventTimeout {
		t.Fatalf("nothing else should be pending: %+v", ev)
	}
}

func TestQuitSignals(t *testing.T) {
	tm, _ := session(t)
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(p[0])
	defer unix.Close(p[1])
	tm.outFD, tm.orig = p[1], &term.State{}
	exited := make(chan int, 1)
	tm.exit = func(code int) { exited <- code }

	signals := make(chan os.Signal, 1)
	go tm.watch(signals)
	defer close(signals)

	signals <- unix.SIGTSTP
	if ev, _ := tm.Next(time.Second); ev != key("ctrl-z") {
		t.Fatalf("SIGTSTP gave %+v, want the ctrl-z key", ev)
	}
	signals <- unix.SIGTERM
	if ev, _ := tm.Next(time.Second); ev.Kind != EventQuit || ev.Text != "SIGTERM" {
		t.Fatalf("SIGTERM gave %+v, want EventQuit", ev)
	}
	select {
	case code := <-exited:
		t.Fatalf("the first quit signal exited with %d", code)
	case <-time.After(30 * time.Millisecond):
	}
	signals <- unix.SIGHUP
	select {
	case code := <-exited:
		if code != 128+int(unix.SIGHUP) {
			t.Errorf("exit status %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("a second quit signal should exit")
	}
	var buf [64]byte
	if n, _ := unix.Read(p[0], buf[:]); !strings.Contains(string(buf[:n]), "\x1b[?1049l") {
		t.Errorf("forced exit should leave the alternate screen: %q", buf[:n])
	}
}

// Plan part 6: in each of 1000 rounds, a random mix of Wake, resize,
// SIGTSTP and a typed key goes in at once. Each must come out exactly
// once, with nothing extra; a watchdog catches a hang.
func TestMixedReasonsRounds(t *testing.T) {
	tm, in := session(t)
	resize, stop := make(chan os.Signal, 1), make(chan os.Signal, 1)
	go tm.watch(resize)
	go tm.watch(stop)
	defer close(resize)
	defer close(stop)
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 1000 {
		want := map[string]bool{}
		mix := rng.IntN(15) + 1
		if mix&1 != 0 {
			tm.Wake()
			want["wake"] = true
		}
		if mix&2 != 0 {
			resize <- unix.SIGWINCH
			want["resize"] = true
		}
		if mix&4 != 0 {
			stop <- unix.SIGTSTP
			want["ctrl-z"] = true
		}
		if mix&8 != 0 {
			unix.Write(in, []byte("j\x1b[999zk")) // an unknown sequence between keys
			want["j"], want["k"] = true, true
		}
		got := map[string]bool{}
		deadline := time.Now().Add(2 * time.Second)
		for len(got) < len(want) {
			if time.Now().After(deadline) {
				t.Fatalf("round %d: hung with %v of %v", round, got, want)
			}
			ev, err := tm.Next(time.Second)
			if err != nil {
				t.Fatal(err)
			}
			name := map[EventKind]string{EventWake: "wake", EventResize: "resize"}[ev.Kind]
			if ev.Kind == EventKey {
				name = ev.Text
			}
			if name == "" || !want[name] || got[name] {
				t.Fatalf("round %d: unexpected %+v (want %v, got %v)", round, ev, want, got)
			}
			got[name] = true
		}
		if ev, _ := tm.Next(time.Millisecond); ev.Kind != EventTimeout {
			t.Fatalf("round %d: extra event %+v", round, ev)
		}
	}
}

// L4 and RECHECK 5: the resize event Stop sends after a resume doesn't
// repaint again (resuming already did), but a real SIGWINCH always does,
// even when the size ends where it was: a shrink and grow while stopped
// can leave the screen damaged.
func TestResizeRepaints(t *testing.T) {
	tm, _ := session(t)
	tm.width, tm.height = 80, 24 // what refreshSize falls back to on a pipe
	tm.prev = [][]cell{{}}
	tm.waker.wake(wakeResume)
	if ev, _ := tm.Next(time.Second); ev.Kind != EventResize || tm.prev == nil {
		t.Fatalf("after a resume: event %+v, screen invalidated %v", ev, tm.prev == nil)
	}
	tm.waker.wake(wakeResize)
	if ev, _ := tm.Next(time.Second); ev.Kind != EventResize || tm.prev != nil {
		t.Fatalf("real SIGWINCH, same size: event %+v, screen invalidated %v", ev, tm.prev == nil)
	}
	tm.prev = [][]cell{{}}
	tm.waker.wake(wakeResume)
	tm.waker.wake(wakeResize)
	if ev, _ := tm.Next(time.Second); ev.Kind != EventResize || tm.prev != nil {
		t.Fatalf("both: event %+v, screen invalidated %v", ev, tm.prev == nil)
	}
	if ev, _ := tm.Next(10 * time.Millisecond); ev.Kind != EventTimeout {
		t.Fatalf("both together give one event, got another: %+v", ev)
	}
}

// Wake reasons that are pending together come one per Next: a quit
// first, then ctrl-z, a resize, and a wake last, so nothing delays a quit.
func TestPendingOrder(t *testing.T) {
	tm, _ := session(t)
	tm.quit.Store(int32(unix.SIGTERM))
	tm.waker.wake(wakeCall | wakeResize | wakeStop | wakeQuit)
	for _, want := range []Event{{Kind: EventQuit, Text: "SIGTERM"}, key("ctrl-z"), {Kind: EventResize}, {Kind: EventWake}} {
		if ev, err := tm.Next(time.Second); err != nil || ev.Kind != want.Kind || ev.Text != want.Text {
			t.Fatalf("got %+v (%v), want %+v", ev, err, want)
		}
	}
	if ev, _ := tm.Next(10 * time.Millisecond); ev.Kind != EventTimeout {
		t.Fatalf("extra event %+v", ev)
	}
}

// stopSignals returns only after the watchers have finished, so a signal
// already received is handled before Close goes on, never after it.
func TestStopSignalsWaitsForWatchers(t *testing.T) {
	tm, _ := session(t)
	c := make(chan os.Signal, 1)
	c <- unix.SIGWINCH
	tm.sigChans = []chan os.Signal{c}
	tm.watchers.Go(func() { tm.watch(c) })
	tm.stopSignals()
	if !tm.waker.take(wakeResize) {
		t.Fatal("stopSignals returned before its watcher handled the signal")
	}
}
