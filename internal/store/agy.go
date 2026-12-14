package store

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// AgyBinding is what an Antigravity pane's own `roar` command learned from
// agy: the conversation and the local agent API credentials agy gives only
// to commands its model runs. The token can drive the session, so the file
// is 0600 and stays on this host.
type AgyBinding struct {
	Conversation string    `json:"conversation"`
	Address      string    `json:"address"`
	Token        string    `json:"token"`
	Exe          string    `json:"exe"`
	Session      string    `json:"session,omitempty"`
	PID          int       `json:"pid"` // agy, as Rex reports the pane's foreground
	At           time.Time `json:"at"`
}

// BindAgy records the pane's agy session, replacing any earlier one.
func (s *Store) BindAgy(block string, b AgyBinding) error {
	if err := safeName(block); err != nil {
		return err
	}
	if err := writeJSON(s.agyPath(block), b); err != nil {
		return err
	}
	s.wakeBlock(block)
	return nil
}

// AgyBinding returns the pane's recorded binding, if any.
func (s *Store) AgyBinding(block string) (AgyBinding, bool) {
	var b AgyBinding
	if safeName(block) != nil || readJSON(s.agyPath(block), &b) != nil {
		return AgyBinding{}, false
	}
	return b, true
}

// UnbindAgy deletes the pane's binding: its agy exited or its token failed.
func (s *Store) UnbindAgy(block string) {
	if safeName(block) == nil {
		os.Remove(s.agyPath(block))
	}
}

// MarkAgyPrompted records that an unbound agy process received the one-time
// bind reminder. It returns true only the first time for that (block, pid).
func (s *Store) MarkAgyPrompted(block string, pid int) bool {
	if safeName(block) != nil || pid <= 0 {
		return false
	}
	path := filepath.Join(s.root, "agy", block+".prompted")
	want := strconv.Itoa(pid)
	if old, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(old)) == want {
		return false
	}
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0o700) != nil {
		return false
	}
	tmp, err := os.CreateTemp(dir, ".prompted-*")
	if err != nil {
		return false
	}
	if _, err := tmp.WriteString(want + "\n"); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return false
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return false
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return false
	}
	return true
}

// PruneAgy deletes bindings and bind-prompt markers whose agy process has
// exited, so dead tokens do not stay on disk when no message goes to their
// pane again. A reused PID keeps a binding; delivery still checks the pane's
// foreground.
func (s *Store) PruneAgy() {
	paths, _ := filepath.Glob(filepath.Join(s.root, "agy", "*.json"))
	for _, p := range paths {
		var b AgyBinding
		if readJSON(p, &b) == nil && b.PID > 0 && !alive(b.PID) {
			os.Remove(p)
		}
	}
	markers, _ := filepath.Glob(filepath.Join(s.root, "agy", "*.prompted"))
	for _, p := range markers {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err != nil || pid <= 0 || !alive(pid) {
			os.Remove(p)
		}
	}
}

// wakeBlock notifies roard about queued messages waiting on block, so a
// newly bound agy pane delivers waiting messages without waiting for a sweep.
func (s *Store) wakeBlock(block string) {
	msgs, err := s.Unfinished(block)
	if err != nil {
		return
	}
	for _, m := range msgs {
		if m.Record.State == Queued {
			s.notify(m.Envelope.ID)
		}
	}
}

func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func (s *Store) agyPath(block string) string {
	return filepath.Join(s.root, "agy", block+".json")
}
