package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type DeletionItem struct {
	ID   string `json:"id"` // "pi:<path>" or "pc:<path>"
	File string `json:"file"`
	OnPi bool   `json:"onPi"` // true: delete from the Pi (it was deleted on the PC)
	Time int64  `json:"time"`
	Size int64  `json:"size"`
}

type DeletionRequest struct {
	Items []DeletionItem `json:"items"`
	// MERGE copies kept files back to the side they were deleted from; PUSH/PULL leave them alone.
	KeptAreRestored bool `json:"keptAreRestored"`
}

// Snapshot is what the window polls.
type Snapshot struct {
	Syncing   bool             `json:"syncing"`
	Status    string           `json:"status"`
	Progress  float64          `json:"progress"`
	Log       []string         `json:"log"`
	Conflicts []Conflict       `json:"conflicts"`
	Deletions *DeletionRequest `json:"deletions"`
}

const maxLogLines = 400

// State is shared between the sync goroutine and the HTTP handlers.
type State struct {
	mu         sync.Mutex
	syncing    bool
	status     string
	progress   float64
	log        []string
	conflicts  []Conflict
	deletions  *DeletionRequest
	conflictCh chan map[string]string
	deletionCh chan []string
	cancel     context.CancelFunc
	done       chan struct{}
	logFile    io.Writer
}

func newState() *State {
	s := &State{status: "Ready to sync."}
	if err := os.MkdirAll(appDir(), 0o755); err == nil {
		path := filepath.Join(appDir(), "musicsync.log")
		if fi, err := os.Stat(path); err == nil && fi.Size() > 1<<20 {
			_ = os.Remove(path)
		}
		if f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
			s.logFile = f
		}
	}
	return s
}

// diag writes app lifecycle events to musicsync.log only (not the window's sync log).
func (s *State) diag(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logFile != nil {
		fmt.Fprintf(s.logFile, "%s [app] %s\n", time.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, args...))
	}
}

func (s *State) logf(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log = append(s.log, line)
	if len(s.log) > maxLogLines {
		s.log = s.log[len(s.log)-maxLogLines:]
	}
	if s.logFile != nil {
		fmt.Fprintf(s.logFile, "%s %s\n", time.Now().Format("2006-01-02 15:04:05"), line)
	}
}

// setStatus updates the headline and also logs it.
func (s *State) setStatus(progress float64, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	s.mu.Lock()
	s.status = msg
	if progress >= 0 {
		s.progress = progress
	}
	s.mu.Unlock()
	s.logf("%s", msg)
}

func (s *State) snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{
		Syncing:   s.syncing,
		Status:    s.status,
		Progress:  s.progress,
		Log:       append(make([]string, 0, len(s.log)), s.log...), // [] not null: the page reads .length
		Conflicts: s.conflicts,
		Deletions: s.deletions,
	}
}

// start runs one sync in the background. Only one sync can run at a time.
func (s *State) start(cfg Config, mode SyncMode) error {
	s.mu.Lock()
	if s.syncing {
		s.mu.Unlock()
		return errors.New("a sync is already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.syncing, s.cancel, s.done = true, cancel, make(chan struct{})
	s.progress, s.log = 0, nil
	done := s.done
	s.mu.Unlock()

	go func() {
		defer close(done)
		defer cancel()
		s.logf("=== %s %s ===", mode, time.Now().Format("2006-01-02 15:04"))
		err := runSync(ctx, cfg, mode, s)
		switch {
		case errors.Is(err, context.Canceled):
			s.setStatus(-1, "Cancelled. Nothing half-copied was left behind.")
		case err != nil:
			s.setStatus(-1, "Error: %v", err)
		}
		s.mu.Lock()
		s.syncing, s.cancel, s.conflicts, s.deletions = false, nil, nil, nil
		s.mu.Unlock()
	}()
	return nil
}

func (s *State) isSyncing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncing
}

func (s *State) cancelSync() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// cancelAndWait stops a running sync and waits (bounded) for it to clean up its temp files.
func (s *State) cancelAndWait(timeout time.Duration) {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

// askConflicts shows the conflict screen and blocks until the user answers or the sync is
// cancelled. Answers map file -> "local" | "remote"; unanswered files are skipped.
func (s *State) askConflicts(ctx context.Context, conflicts []Conflict) (map[string]string, error) {
	ch := make(chan map[string]string, 1)
	s.mu.Lock()
	s.conflicts, s.conflictCh = conflicts, ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.conflicts, s.conflictCh = nil, nil
		s.mu.Unlock()
	}()
	select {
	case answer := <-ch:
		return answer, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *State) resolveConflicts(answer map[string]string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conflictCh == nil {
		return false
	}
	s.conflictCh <- answer
	s.conflictCh = nil
	return true
}

// askDeletions shows the deletion screen and returns the IDs the user approved.
func (s *State) askDeletions(ctx context.Context, req DeletionRequest) (map[string]bool, error) {
	ch := make(chan []string, 1)
	s.mu.Lock()
	s.deletions, s.deletionCh = &req, ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.deletions, s.deletionCh = nil, nil
		s.mu.Unlock()
	}()
	select {
	case ids := <-ch:
		approved := make(map[string]bool, len(ids))
		for _, id := range ids {
			approved[id] = true
		}
		return approved, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *State) resolveDeletions(ids []string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deletionCh == nil {
		return false
	}
	s.deletionCh <- ids
	s.deletionCh = nil
	return true
}
