package flock

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

func TestSerialInProcess(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "x", "a.lock"))
	tu.Must(t, !(New(l.path) != l), "registry should return the same lock")
	var inside, maxInside int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := l.Acquire(context.Background())
			if err != nil {
				t.Error(err)
				return
			}
			n := atomic.AddInt32(&inside, 1)
			if n > atomic.LoadInt32(&maxInside) {
				atomic.StoreInt32(&maxInside, n)
			}
			time.Sleep(2 * time.Millisecond)
			atomic.AddInt32(&inside, -1)
			rel()
		}()
	}
	wg.Wait()
	tu.Mustf(t, maxInside == 1, "lock not exclusive: %d", maxInside)
}

func TestCrossProcessBlocksAndTimesOut(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	p := filepath.Join(t.TempDir(), "b.lock")
	_ = os.WriteFile(p, nil, 0o600)
	cmd := exec.Command("python3", "-c", "import fcntl,sys,time;f=open(sys.argv[1],'w');fcntl.flock(f,fcntl.LOCK_EX);print('ok',flush=True);time.sleep(2)", p)
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	buf := make([]byte, 3)
	_, _ = out.Read(buf)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := New(p).Acquire(ctx); err == nil {
		t.Fatal("expected timeout while another process holds the lock")
	}
}

func TestAcquireCancelledWhileMutexHeld(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), "c.lock"))
	rel, err := l.Acquire(context.Background())
	tu.Must(t, err == nil, err)
	defer rel()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := l.Acquire(ctx); err == nil {
		t.Fatal("want ctx error")
	}
}

func TestAcquireBadPath(t *testing.T) {
	if _, err := New("/dev/null/x.lock").Acquire(context.Background()); err == nil {
		t.Fatal("want error")
	}
}
