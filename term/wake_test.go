package term

import (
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
	go tm.watch(signals, make(chan struct{}))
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
	go tm.watch(signals, make(chan struct{}))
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
