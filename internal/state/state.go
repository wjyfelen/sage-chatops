// Package state persists per-chat runtime state with atomic writes
// (temp file + fsync + rename) and tolerates corrupted files by backing them
// up and starting empty.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// GroupScope is the scope key of the main (non-thread) chat surface.
const GroupScope = ""

// WriteFileAtomic writes data to a temp file in the same directory, fsyncs
// it, then renames it over path.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".tmp-"+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func(e error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return e
	}
	if _, err := f.Write(data); err != nil {
		return cleanup(err)
	}
	if err := f.Sync(); err != nil {
		return cleanup(err)
	}
	if err := f.Chmod(perm); err != nil {
		return cleanup(err)
	}
	if err := f.Close(); err != nil {
		return cleanup(err)
	}
	return os.Rename(tmp, path)
}

// Session is one Claude conversation plus its rollover bookkeeping.
type Session struct {
	ID       string    `json:"id"`
	Turns    int       `json:"turns"` // answers since the session was started or rolled over
	Born     time.Time `json:"born"`  // when the session was started or rolled over
	LastUsed time.Time `json:"last_used"`
	SeenMs   int64     `json:"seen_ms,omitempty"` // thread watermark: newest message already observed
	// Handover is the note a rolled-over session left behind. It is set while
	// ID is empty and goes into the appended system prompt of the next run,
	// which starts the new session.
	Handover string `json:"handover,omitempty"`
}

// Ask is a set of changes proposed by Claude that waits for approval.
type Ask struct {
	Changes   []string  `json:"changes"`
	SessionID string    `json:"session_id"`
	Asker     string    `json:"asker,omitempty"` // member whose question proposed the changes
	At        time.Time `json:"at"`
}

// ChatState is everything persisted for one chat.
type ChatState struct {
	CursorMs  int64               `json:"cursor_ms"`
	Group     Session             `json:"group_session"`
	Threads   map[string]*Session `json:"thread_sessions"`
	Processed []string            `json:"processed_ids"`
	Asks      map[string]*Ask     `json:"asks"`
}

// Store guards one chat's state file.
type Store struct {
	mu        sync.Mutex
	path      string
	maxIDs    int
	maxThread int
	st        ChatState
	seen      map[string]struct{}
}

// Open loads (or initialises) the state file. A corrupted file is renamed to
// "<path>.corrupt-<unix>" and an empty state is used; the returned warning is
// non-nil in that case so the caller can log it.
func Open(path string, maxIDs, maxThreads int) (*Store, error, error) {
	s := &Store{path: path, maxIDs: maxIDs, maxThread: maxThreads}
	raw, err := os.ReadFile(path)
	var warn error
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, nil, err
	default:
		if jerr := json.Unmarshal(raw, &s.st); jerr != nil {
			bak := fmt.Sprintf("%s.corrupt-%d", path, time.Now().Unix())
			_ = os.Rename(path, bak)
			s.st = ChatState{}
			warn = fmt.Errorf("state file %s corrupted (%v); backed up to %s", path, jerr, bak)
		}
	}
	s.init()
	return s, warn, nil
}

func (s *Store) init() {
	if s.st.Threads == nil {
		s.st.Threads = map[string]*Session{}
	}
	if s.st.Asks == nil {
		s.st.Asks = map[string]*Ask{}
	}
	s.seen = make(map[string]struct{}, len(s.st.Processed))
	for _, id := range s.st.Processed {
		s.seen[id] = struct{}{}
	}
}

// Save writes the state atomically.
func (s *Store) Save() error {
	s.mu.Lock()
	data, err := json.MarshalIndent(&s.st, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return WriteFileAtomic(s.path, data, 0o600)
}

// Snapshot returns a deep-enough copy for read-only inspection.
func (s *Store) Snapshot() ChatState {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.st
	cp.Threads = make(map[string]*Session, len(s.st.Threads))
	for k, v := range s.st.Threads {
		vv := *v
		cp.Threads[k] = &vv
	}
	cp.Asks = make(map[string]*Ask, len(s.st.Asks))
	for k, v := range s.st.Asks {
		vv := *v
		vv.Changes = append([]string(nil), v.Changes...)
		cp.Asks[k] = &vv
	}
	cp.Processed = append([]string(nil), s.st.Processed...)
	return cp
}

// Cursor returns the poll cursor (unix ms).
func (s *Store) Cursor() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.CursorMs
}

// AdvanceCursor moves the cursor forward (never backwards).
func (s *Store) AdvanceCursor(ms int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ms > s.st.CursorMs {
		s.st.CursorMs = ms
	}
}

// Seen reports whether a message id was already processed.
func (s *Store) Seen(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.seen[id]
	return ok
}

// MarkProcessed records a message id, evicting the oldest beyond capacity.
func (s *Store) MarkProcessed(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[id]; ok {
		return
	}
	s.seen[id] = struct{}{}
	s.st.Processed = append(s.st.Processed, id)
	for s.maxIDs > 0 && len(s.st.Processed) > s.maxIDs {
		delete(s.seen, s.st.Processed[0])
		s.st.Processed = s.st.Processed[1:]
	}
}

// Session returns a copy of the session for scope (zero value when none).
func (s *Store) Session(scope string) Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if scope == GroupScope {
		return s.st.Group
	}
	if t, ok := s.st.Threads[scope]; ok {
		return *t
	}
	return Session{}
}

// PutSession stores the session for scope; thread sessions are kept as an
// LRU bounded by the configured capacity.
func (s *Store) PutSession(scope string, sess Session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if scope == GroupScope {
		s.st.Group = sess
		return
	}
	cp := sess
	s.st.Threads[scope] = &cp
	s.evictThreads()
}

func (s *Store) evictThreads() {
	if s.maxThread <= 0 || len(s.st.Threads) <= s.maxThread {
		return
	}
	keys := make([]string, 0, len(s.st.Threads))
	for k := range s.st.Threads {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return s.st.Threads[keys[i]].LastUsed.Before(s.st.Threads[keys[j]].LastUsed)
	})
	for _, k := range keys[:len(keys)-s.maxThread] {
		delete(s.st.Threads, k)
	}
}

// ThreadScopes lists known thread scopes, most recently used first.
func (s *Store) ThreadScopes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.st.Threads))
	for k := range s.st.Threads {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return s.st.Threads[keys[i]].LastUsed.After(s.st.Threads[keys[j]].LastUsed)
	})
	return keys
}

// ResetSessions forgets every conversation and waiting approval while
// keeping the processed-id set and the cursor, so history is not replayed.
func (s *Store) ResetSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.st.Group = Session{}
	s.st.Threads = map[string]*Session{}
	s.st.Asks = map[string]*Ask{}
}

// Ask returns the approval waiting in scope, if any.
func (s *Store) Ask(scope string) (Ask, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.st.Asks[scope]
	if !ok {
		return Ask{}, false
	}
	return *a, true
}

// SetAsk stores (or with nil, clears) the approval waiting in scope.
func (s *Store) SetAsk(scope string, a *Ask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a == nil {
		delete(s.st.Asks, scope)
		return
	}
	cp := *a
	s.st.Asks[scope] = &cp
}
