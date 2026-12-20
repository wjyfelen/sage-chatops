package bot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wjyfelen/sage-chatops/internal/im"
	tu "github.com/wjyfelen/sage-chatops/internal/testutil"
)

func TestEventAdmissionDedupsWithPoll(t *testing.T) {
	r := newRig(t, "", "")
	m := ask("from the event stream")

	// The event arrives first; the queued question is answered once.
	r.w.AcceptEvent(context.Background(), m)
	r.drain()
	tu.Mustf(t, len(r.claude.all()) == 1, "event produced %d runs", len(r.claude.all()))

	// The reconciliation poll later sees the same id. It must not answer again.
	r.poll(m)
	tu.Mustf(t, len(r.claude.all()) == 1, "poll duplicated an event: %d runs", len(r.claude.all()))
}

func TestEventsModeSlowsPollingToReconcile(t *testing.T) {
	r := newRig(t, "", `,"im":{"events":{"enabled":true,"reconcile_sec":30}}`)
	tu.Mustf(t, r.w.pollEvery == 30*time.Second, "poll every %s", r.w.pollEvery)
}

func TestEventsFallbackReScansRollingWindow(t *testing.T) {
	r := newRig(t, "", `,"im":{"events":{"enabled":true,"reconcile_sec":30,"reconcile_window_sec":1800}}`)
	r.poll(ask("seen by the fallback"))
	want := r.now.Add(-30 * time.Minute).UnixMilli()
	tu.Mustf(t, len(r.reader.windowSince) > 0 && r.reader.windowSince[0] == want,
		"window read since %v, want %d", r.reader.windowSince, want)
	tu.Mustf(t, len(r.reader.since) > 0 && r.reader.since[0] != want,
		"the window must be a separate read, cursor read was %v", r.reader.since)

	// A cursor older than the window still wins, so downtime longer than
	// the window is caught up instead of being skipped.
	r2 := newRig(t, "", `,"im":{"events":{"enabled":true,"reconcile_sec":30,"reconcile_window_sec":1800}}`)
	old := r2.now.Add(-2 * time.Hour).UnixMilli()
	r2.w.store.AdvanceCursor(old)
	r2.poll(ask("after a long sleep"))
	tu.Mustf(t, len(r2.reader.since) > 0 && r2.reader.since[0] == old, "long-sleep read since %v, want %d", r2.reader.since, old)
	tu.Mustf(t, len(r2.reader.windowSince) > 0 && r2.reader.windowSince[0] == want, "long-sleep window since %v, want %d", r2.reader.windowSince, want)
}

func TestWindowCatchesMessageMissedByCursorRead(t *testing.T) {
	r := newRig(t, "", `,"im":{"events":{"enabled":true,"reconcile_sec":30,"reconcile_window_sec":1800}}`)
	missed := ask("missed by the cursor read")
	r.reader.windowNext = []im.Message{missed}
	r.poll() // cursor read returns nothing, the window sees the missed question
	tu.Mustf(t, len(r.claude.all()) == 1, "window did not admit the missed question: %d runs", len(r.claude.all()))
}

func TestWindowFailureDoesNotBlockCursorRound(t *testing.T) {
	r := newRig(t, "", `,"im":{"events":{"enabled":true,"reconcile_sec":30,"reconcile_window_sec":1800}}`)
	r.reader.windowErr = errors.New("window read failed")
	r.poll(ask("still answered"))
	tu.Mustf(t, len(r.claude.all()) == 1, "a failed safety window blocked the cursor round: %d runs", len(r.claude.all()))
}

func TestWindowDoesNotAdvanceCursor(t *testing.T) {
	r := newRig(t, "", `,"im":{"events":{"enabled":true,"reconcile_sec":30,"reconcile_window_sec":1800}}`)
	r.reader.windowNext = []im.Message{ask("only the window saw this")}
	r.poll()
	tu.Mustf(t, r.w.store.Cursor() == 0, "window read moved the cursor to %d", r.w.store.Cursor())
}

func TestDeliverRoutesEventsByGroup(t *testing.T) {
	r := newRig(t, "", "")
	b, err := New(r.deps())
	tu.Must(t, err == nil, err)
	m := ask("routed")
	b.deliver(context.Background(), m)
	select {
	case task := <-b.Workers()[0].queue:
		tu.Mustf(t, task.msg.ID == m.ID && task.scope == "", "routed task: %+v", task)
	default:
		t.Fatal("event was not queued")
	}
	b.deliver(context.Background(), im.Message{ID: "om_other", GroupID: "not-served"})
	select {
	case task := <-b.Workers()[0].queue:
		tu.Mustf(t, false, "unknown chat was admitted: %+v", task)
	default:
	}
}
