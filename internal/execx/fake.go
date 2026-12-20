package execx

import (
	"context"
	"sync"
)

// Fake is a scriptable Commander for tests. Handler decides the result of
// each call; every call is recorded.
type Fake struct {
	mu            sync.Mutex
	calls         []Spec
	Handler       func(ctx context.Context, s Spec) (Result, error)
	StreamHandler func(ctx context.Context, s Spec, onLine func([]byte)) (Result, error)
}

// Run records the call and delegates to Handler (zero Result when nil).
func (f *Fake) Run(ctx context.Context, s Spec) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	h := f.Handler
	f.mu.Unlock()
	if h == nil {
		return Result{}, nil
	}
	return h(ctx, s)
}

// Stream records the call and delegates to StreamHandler (zero Result when
// nil). It satisfies execx.Streamer, so tests can drive lark-cli's event
// command without starting a process.
func (f *Fake) Stream(ctx context.Context, s Spec, onLine func([]byte)) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	h := f.StreamHandler
	f.mu.Unlock()
	if h == nil {
		return Result{}, nil
	}
	return h(ctx, s, onLine)
}

// Calls returns a copy of the recorded calls.
func (f *Fake) Calls() []Spec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Spec(nil), f.calls...)
}
