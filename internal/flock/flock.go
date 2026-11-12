// Package flock provides a cross-process exclusive lock backed by the
// operating system's native file lock (flock(2)), combined with an
// in-process mutex so goroutines of the same process never contend on the
// file descriptor.
package flock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Lock is a named cross-process lock.
type Lock struct {
	path string
	mu   sync.Mutex
}

var (
	registryMu sync.Mutex
	registry   = map[string]*Lock{}
)

// New returns the process-wide Lock for path (one instance per path so the
// in-process mutex is shared by every caller).
func New(path string) *Lock {
	registryMu.Lock()
	defer registryMu.Unlock()
	if l, ok := registry[path]; ok {
		return l
	}
	l := &Lock{path: path}
	registry[path] = l
	return l
}

// pollInterval is how often a blocked acquirer retries the file lock.
const pollInterval = 20 * time.Millisecond

// Acquire blocks until the lock is held or ctx is done. The returned
// function releases it.
func (l *Lock) Acquire(ctx context.Context) (func(), error) {
	if err := lockMutex(ctx, &l.mu); err != nil {
		return nil, err
	}
	f, err := l.open()
	if err != nil {
		l.mu.Unlock()
		return nil, err
	}
	if err := flockWait(ctx, f); err != nil {
		_ = f.Close()
		l.mu.Unlock()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		l.mu.Unlock()
	}, nil
}

func (l *Lock) open() (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return nil, err
	}
	return os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0o600)
}

func lockMutex(ctx context.Context, mu *sync.Mutex) error {
	for !mu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
	return nil
}

func flockWait(ctx context.Context, f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}
