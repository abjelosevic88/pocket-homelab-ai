package relay

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/relay/wantest"
)

func shortLinger(t *testing.T, d time.Duration) {
	t.Helper()
	old := execLinger
	execLinger = d
	t.Cleanup(func() { execLinger = old })
}

// slowWriter takes its time over every write, like a link that is slower
// than the command printing into it.
type slowWriter struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	delay time.Duration
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// A command that ended leaves the end of what it printed in the pipe. All of
// it is sent, however long the sending takes: execLinger is only for a pipe
// that stays open with nothing in it. (Cutting there gave the server the
// first megabyte of a session file as if it were the whole file, and a
// rewind then said the message was "not in the agent history yet".)
func TestOutPipeSendsWhatAnEndedCommandLeft(t *testing.T) {
	shortLinger(t, 50*time.Millisecond)
	o, w, err := newOutPipe()
	if err != nil {
		t.Fatal(err)
	}
	want := bytes.Repeat([]byte("0123456789abcdef"), 60000/16) // fits a pipe
	sw := &slowWriter{delay: 200 * time.Millisecond}
	go o.pump(sw)
	if _, err := w.Write(want); err != nil {
		t.Fatal(err)
	}
	// the command ended, and a background child still holds its output
	o.end()
	select {
	case <-o.done:
	case <-time.After(10 * time.Second):
		t.Fatal("pump did not end with the pipe held open")
	}
	w.Close()
	if got := sw.buf.Bytes(); !bytes.Equal(got, want) {
		t.Fatalf("got %d of %d bytes", len(got), len(want))
	}
}

// The whole of a large output arrives over a link slower than the command:
// sending it takes longer than the command and execLinger together.
func TestExecLargeOutputOverSlowLink(t *testing.T) {
	want := bytes.Repeat([]byte("0123456789abcde\n"), (1200<<10)/16)
	f := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(f, want, 0o600); err != nil {
		t.Fatal(err)
	}
	p := startPair(t, pairOpts{wan: &wantest.Options{Latency: 20 * time.Millisecond, Bandwidth: 300 << 10}})
	var out, errb bytes.Buffer
	res, err := p.c.Exec(context.Background(), ExecRequest{Script: `cat -- "$1"`, Args: []string{f}, Stdout: &out, Stderr: &errb})
	if err != nil || res.Code != 0 {
		t.Fatalf("%+v %v %q", res, err, errb.String())
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("got %d of %d bytes", out.Len(), len(want))
	}
}

// A background child that keeps the output open does not hold the exit.
func TestExecBackgroundChildDoesNotHoldTheExit(t *testing.T) {
	shortLinger(t, 200*time.Millisecond)
	p := startPair(t, pairOpts{})
	var out bytes.Buffer
	start := time.Now()
	res, err := p.c.Exec(context.Background(), ExecRequest{Script: `sleep 6 & echo hi`, Stdout: &out})
	if err != nil || res.Code != 0 || out.String() != "hi\n" {
		t.Fatalf("got %+v %v %q", res, err, out.String())
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the exit waited %v for the background child", d)
	}
}
