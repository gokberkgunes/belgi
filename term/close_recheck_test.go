// From the second recheck (RECHECK-2 finding C), as supplied: a Close
// whose restore fails must not touch its descriptors again on a second
// Close, after their numbers have been reused.
package term

import (
	"context"
	"testing"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

func TestRecheckRepeatedClose(t *testing.T) {
	_, slave := openPty(t)
	tty := int(slave.Fd())
	saved, err := term.GetState(tty)
	if err != nil {
		t.Fatal(err)
	}
	r, w := pipePair(t)
	// Reserve two private fd numbers. Simulate a bad input descriptor
	// without closing the test process's own stdin or stdout.
	in, err := unix.Dup(tty)
	if err != nil {
		t.Fatal(err)
	}
	out, err := unix.Dup(tty)
	if err != nil {
		t.Fatal(err)
	}
	// Make input a pipe, so the first restore fails with ENOTTY.
	if err := unix.Dup2(r, in); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(in)
	tm := &Term{in: in, outFD: out, ownsOut: true, old: saved, ctx: context.Background()}
	if err := tm.Close(); err == nil {
		t.Fatal("setup failed to induce restore error")
	}
	// These numbers now refer to a working terminal and an unrelated pipe.
	if err := unix.Dup2(tty, in); err != nil {
		t.Fatal(err)
	}
	if err := unix.Dup2(w, out); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(out)
	_ = tm.Close()
	if data := readAll(r); data != "" {
		t.Fatalf("second Close wrote to a reused fd: %q", data)
	}
}
