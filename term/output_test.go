package term

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBlockedOutputCanBeCanceled(t *testing.T) {
	_, w := stalledPipe(t)
	ctx, cancel := context.WithTimeout(context.Background(), 70*time.Millisecond)
	defer cancel()
	start := time.Now()
	n, err := (outputWriter{ctx: ctx, fd: w}).Write([]byte("frame"))
	if n != 0 || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("blocked Write returned %d, %v after %s", n, err, time.Since(start))
	}
}
