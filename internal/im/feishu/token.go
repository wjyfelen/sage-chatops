package feishu

import (
	"context"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wjyfelen/claude-chatops-bot/internal/im"
)

// expiryOf finds the access-token expiry in the user block of "auth status".
// The field name is not a stable contract, so the first key (sorted) that
// mentions "expire" but not "refresh" and holds a usable time wins. Values
// may be unix seconds or milliseconds (number or string) or text times.
func expiryOf(u map[string]any) int64 {
	keys := make([]string, 0, len(u))
	for k := range u {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lk := strings.ToLower(k)
		if !strings.Contains(lk, "expire") || strings.Contains(lk, "refresh") {
			continue
		}
		var ms int64
		switch v := u[k].(type) {
		case float64:
			ms = parseTimeMs(strconv.FormatInt(int64(v), 10))
		case string:
			ms = parseTimeMs(v)
		}
		if ms > 0 {
			return ms
		}
	}
	return 0
}

// Renewer performs a call that makes lark-cli refresh the operator token.
type Renewer interface {
	Renew(ctx context.Context) error
}

// Freshener keeps the operator token from lapsing while the daemon runs: it
// sleeps until Ahead before the reported expiry (at most Check at a time),
// then triggers a renewal and checks again after Retry.
type Freshener struct {
	Auth    im.Auth
	Renewer Renewer
	Ahead   time.Duration
	Check   time.Duration
	Retry   time.Duration
	Now     func() time.Time
	Log     *slog.Logger
}

// Run loops until ctx is cancelled.
func (f *Freshener) Run(ctx context.Context) {
	for {
		wait := f.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (f *Freshener) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// tick does one round and returns how long to sleep afterwards.
func (f *Freshener) tick(ctx context.Context) time.Duration {
	id, err := f.Auth.Identity(ctx)
	if err != nil {
		f.Log.Warn("token: identity check failed", "err", err)
		return f.Retry
	}
	if id.ExpiresMs == 0 {
		return f.Check
	}
	left := time.UnixMilli(id.ExpiresMs).Sub(f.now())
	if left > f.Ahead {
		return min(left-f.Ahead, f.Check)
	}
	if err := f.Renewer.Renew(ctx); err != nil {
		f.Log.Warn("token: renewal call failed", "err", err)
	} else {
		f.Log.Info("token: renewal call made", "expired_in", left.Round(time.Second))
	}
	return f.Retry
}
