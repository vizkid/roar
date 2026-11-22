package store

import (
	"os"
	"path/filepath"
)

// NotifyDir is the directory roard watches. Every stored message and every
// state change leaves an empty file named after the message there.
// Watching one directory is cheaper than watching every message: on macOS
// kqueue opens each file of a watched directory.
func (s *Store) NotifyDir() string { return filepath.Join(s.root, "notify") }

// notify marks a message changed. It runs after the change is durable and
// never fails the change: roard also reconciles on start and on its timer.
func (s *Store) notify(id string) {
	dir := s.NotifyDir()
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	f, err := os.OpenFile(filepath.Join(dir, id), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err == nil {
		f.Close()
	}
}

func (s *Store) queueMarker(block string) string {
	return filepath.Join(s.root, "panes", block+".queued")
}

// markQueued replaces the marker so rapid writes still change its identity.
func (s *Store) markQueued(block string) {
	path := s.queueMarker(block)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".queued-*")
	if err != nil {
		return
	}
	tmp.Close()
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
	}
}

// TakeNotified lists the changed messages and clears their marks. A mark is
// removed before the caller reads the record, so a change made after the
// removal leaves a new mark and is never lost.
func (s *Store) TakeNotified() ([]string, error) {
	entries, err := os.ReadDir(s.NotifyDir())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if safeName(e.Name()) != nil {
			continue
		}
		if err := os.Remove(filepath.Join(s.NotifyDir(), e.Name())); err == nil {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

// DaemonLock marks the live roard. One runs per store.
type DaemonLock struct{ f *os.File }

// HoldDaemon takes roard.lock. ErrBusy means another roard runs.
func (s *Store) HoldDaemon() (*DaemonLock, error) {
	f, err := tryLock(filepath.Join(s.root, "roard.lock"))
	if err != nil {
		return nil, err
	}
	return &DaemonLock{f: f}, nil
}

// Release lets another roard start.
func (l *DaemonLock) Release() error { return unlock(l.f) }

// DaemonLive reports whether a roard holds roard.lock. It costs one flock,
// so a command can check it after every hold.
func (s *Store) DaemonLive() bool {
	l, err := s.HoldDaemon()
	if err != nil {
		return true
	}
	l.Release()
	return false
}
