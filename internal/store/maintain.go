package store

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultRetention is how long a finished message stays, so a late reply
// can still find its original: store.retention's default.
const DefaultRetention = 7 * 24 * time.Hour

// PruneIfDue shares one retention sweep across concurrent senders.
func (s *Store) PruneIfDue(now time.Time) error {
	stamp := filepath.Join(s.root, "prune.last")
	recent := func() bool {
		info, err := os.Stat(stamp)
		if err != nil {
			return false
		}
		age := now.Sub(info.ModTime())
		return age >= 0 && age < time.Minute
	}
	if recent() {
		return nil
	}
	lock, err := tryLock(filepath.Join(s.root, "prune.lock"))
	if errors.Is(err, ErrBusy) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock(lock)
	if recent() {
		return nil
	}
	if err := s.Prune(now); err != nil {
		return err
	}
	if err := os.WriteFile(stamp, nil, 0600); err != nil {
		return err
	}
	return os.Chtimes(stamp, now, now)
}

// Prune removes finished messages older than s.Retention, and their sent
// records. Unread messages are never pruned.
func (s *Store) Prune(now time.Time) error {
	all, err := s.allWhere(func(r Record) bool {
		return r.State.Final() && r.State != Undeliverable && r.Reason != "recipient_closed" && r.Reason != "dead_pane" && now.Sub(r.UpdatedAt) >= s.Retention
	})
	if err != nil {
		return err
	}
	for _, m := range all {
		if !m.Record.State.Final() || now.Sub(m.Record.UpdatedAt) < s.Retention {
			continue
		}
		c, err := s.Claim(m.Envelope.ID)
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		os.Remove(filepath.Join(s.root, "ids", m.Envelope.ID))
		os.Remove(filepath.Join(s.NotifyDir(), m.Envelope.ID))
		err = os.RemoveAll(m.Dir)
		c.Release()
		if err != nil {
			return err
		}
	}
	sent, _ := filepath.Glob(filepath.Join(s.root, "sent", "rm-*.json"))
	for _, f := range sent {
		if info, err := os.Stat(f); err == nil && now.Sub(info.ModTime()) > s.Retention {
			id := strings.TrimSuffix(filepath.Base(f), ".json")
			if _, err := s.Get(id); err == nil {
				continue
			}
			if _, err := os.Stat(filepath.Join(s.root, "outbox", "ids", id)); err == nil {
				continue
			}
			os.Remove(f)
		}
	}
	return nil
}

// SettleOrphans moves messages whose deliverer died mid-call to unknown:
// submitting ones, whose pasted text may sit in the composer, and ones a
// Codex sender wrote, whose turn may have run. Nothing may retry them
// automatically. Claude's adapter keeps messages written while it waits for
// receipt, so its writes stay.
func (s *Store) SettleOrphans(now time.Time) (int, error) {
	all, err := s.allWhere(func(r Record) bool { return orphanReason(r) != "" })
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range all {
		reason := orphanReason(m.Record)
		if reason == "" {
			continue
		}
		c, err := s.Claim(m.Envelope.ID)
		if errors.Is(err, ErrBusy) {
			continue // still being typed
		}
		if err != nil {
			return n, err
		}
		if orphanReason(c.Message().Record) == reason {
			err = c.Move(Unknown, now, func(r *Record) { r.Reason = reason })
			if err == nil {
				n++
			}
		}
		c.Release()
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

func orphanReason(r Record) string {
	switch {
	case r.State == Submitting:
		return "interrupted_while_typing"
	case r.State == Written && (strings.HasPrefix(r.Writer, "codex:") || strings.HasPrefix(r.Writer, "agy:")):
		return "interrupted_while_writing"
	case r.State == Written && strings.HasPrefix(r.Writer, "agy-hook:"):
		if pid := agyHookPID(r.Writer); pid <= 0 || !alive(pid) {
			return "interrupted_while_writing"
		}
	}
	return ""
}

func agyHookPID(writer string) int {
	rest, ok := strings.CutPrefix(writer, "agy-hook:")
	if !ok {
		return 0
	}
	raw, _, _ := strings.Cut(rest, ":")
	pid, err := strconv.Atoi(raw)
	if err != nil {
		return 0
	}
	return pid
}
