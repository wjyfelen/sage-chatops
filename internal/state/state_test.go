package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tu "github.com/wjyfelen/claude-chatops-bot/internal/testutil"
)

func TestWriteFileAtomic(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "f.json")
	if err := WriteFileAtomic(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	tu.Mustf(t, !(err != nil || fi.Mode().Perm() != 0o600), "bad file: %v %v", fi, err)
	if err := WriteFileAtomic("/dev/null/x/y", []byte("x"), 0o600); err == nil {
		t.Fatal("want error")
	}
}

func TestStoreRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.json")
	s, warn, err := Open(p, 3, 2)
	tu.Must(t, err == nil && warn == nil, err, warn)
	for _, id := range []string{"a", "b", "c", "d", "d"} {
		s.MarkProcessed(id)
	}
	tu.Must(t, tu.Sprint(s.Seen("a"), s.Seen("d")) == "false true", "fifo eviction wrong")
	s.AdvanceCursor(10)
	s.AdvanceCursor(5)
	now := time.Now()
	s.PutSession(GroupScope, Session{ID: "g"})
	s.PutSession("t1", Session{ID: "1", LastUsed: now.Add(-3 * time.Minute)})
	s.PutSession("t2", Session{ID: "2", LastUsed: now.Add(-2 * time.Minute)})
	s.PutSession("t3", Session{ID: "3", LastUsed: now})
	s.SetAsk("t3", &Ask{Changes: []string{"rm"}})
	tu.Must(t, s.Save() == nil, "save")
	s2, _, err := Open(p, 3, 2)
	tu.Must(t, err == nil, err)
	pend, ok := s2.Ask("t3")
	got := tu.Sprint(s2.Cursor(), s2.Session(GroupScope).ID, s2.Session("t1").ID, s2.Session("t3").ID, s2.ThreadScopes(), pend.Changes[0], ok, s2.Seen("d"))
	tu.Mustf(t, got == "10 g  3 [t3 t2] rm true true", "bad reload: %s", got)
	s2.ResetSessions()
	snap := s2.Snapshot()
	got = tu.Sprint(snap.Group.ID, len(snap.Threads), len(snap.Asks), len(snap.Processed), snap.CursorMs)
	tu.Mustf(t, got == " 0 0 3 10", "reset wrong: %s", got)
	s2.SetAsk("x", nil)
	_, ok = s2.Ask("x")
	tu.Must(t, !ok, "pending should be cleared")
}

func TestStoreCorrupted(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.json")
	_ = os.WriteFile(p, []byte("{not json"), 0o600)
	s, warn, err := Open(p, 10, 10)
	tu.Mustf(t, !(err != nil || warn == nil || s.Cursor() != 0), "want warn and empty state: %v %v", err, warn)
	ents, _ := os.ReadDir(dir)
	tu.Mustf(t, !(len(ents) != 1 || !strings.Contains(ents[0].Name(), "corrupt")), "backup missing: %v", ents)
}

func TestOpenUnreadable(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := Open(dir, 1, 1); err == nil {
		t.Fatal("want error reading a directory")
	}
}
