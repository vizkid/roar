// Package outbox keeps outgoing messages durable through delivery.
package outbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/remote"
	"github.com/vizkid/roar/internal/store"
)

// Queue uses an isolated store that native adapters never deliver directly.
type Queue struct {
	Store  *store.Store
	Now    func() time.Time
	Send   func(context.Context, envelope.Envelope, map[string][]byte) (remote.Result, error)
	Status func(context.Context, envelope.Envelope) (remote.Result, error)
	Delay  func(int) time.Duration
}

// Open inherits the host's storage limits for the outgoing queue.
func Open(parent *store.Store) (*store.Store, error) {
	st, err := store.Open(filepath.Join(parent.Root(), "outbox"))
	if err == nil {
		st.Limits = parent.Limits
		st.Retention = parent.Retention
	}
	return st, err
}

// Put persists the immutable envelope and attachments before any network call.
func (q *Queue) Put(e envelope.Envelope, files map[string][]byte) error {
	_, err := q.Store.PutWithFiles(e, q.Now(), files)
	return err
}

// Attempt owns the record across the network call. A restart can inspect an
// interrupted write, but cannot assume that missing evidence means no delivery.
func (q *Queue) Attempt(ctx context.Context, id string) (remote.Result, error) {
	c, err := q.Store.Claim(id)
	if err != nil {
		return remote.Result{}, err
	}
	defer c.Release()
	m := c.Message()
	result := remote.Result{ID: id, State: string(m.Record.State), Reason: m.Record.HoldReason}
	if result.Reason == "" {
		result.Reason = m.Record.Reason
	}
	if m.Record.State != store.Queued && m.Record.State != store.Written && m.Record.State != store.Forwarded && m.Record.State != store.Unknown {
		return result, nil
	}
	if q.Now().Before(m.Record.NextAttempt) {
		return result, nil
	}
	if m.Record.State == store.Unknown {
		r, err := q.Status(ctx, m.Envelope)
		if err != nil {
			return result, err
		}
		if r.State != "missing" && r.State != "unknown" {
			return r, q.observe(c, r)
		}
		return result, c.Move(store.Unknown, q.Now(), func(r *store.Record) { r.NextAttempt = q.Now().Add(q.Delay(0)) })
	}
	if m.Record.State == store.Written || m.Record.State == store.Forwarded {
		r, err := q.Status(ctx, m.Envelope)
		if err != nil {
			return result, err
		}
		if r.State != "missing" {
			return r, q.observe(c, r)
		}
		result.State, result.Reason = "unknown", "interrupted_outgoing_send"
		return result, c.Move(store.Unknown, q.Now(), func(r *store.Record) { r.Reason = result.Reason })
	}
	files := map[string][]byte{}
	for _, f := range m.Envelope.Files {
		data, err := os.ReadFile(filepath.Join(m.Dir, "files", f.Name))
		if err != nil {
			return result, err
		}
		if !f.Matches(data) {
			return result, errors.New("outbox attachment failed digest check")
		}
		files[f.Name] = data
	}
	if err := c.Move(store.Written, q.Now(), func(r *store.Record) { r.Writer = "outbox"; r.Attempts++ }); err != nil {
		return result, err
	}
	r, sendErr := q.Send(ctx, m.Envelope, files)
	if sendErr == nil {
		return r, q.observe(c, r)
	}
	next, reason := store.Queued, "remote_unreachable"
	switch {
	case errors.Is(sendErr, remote.ErrCapacity):
		reason = "remote_capacity"
	case errors.Is(sendErr, remote.ErrUnknown):
		next, reason = store.Unknown, "remote_outcome_unknown"
	case errors.Is(sendErr, remote.ErrRefused):
		next, reason = store.Undeliverable, sendErr.Error()
	}
	err = c.Move(next, q.Now(), func(r *store.Record) {
		r.Reason = reason
		if next == store.Queued {
			r.HoldReason = reason
			r.NextAttempt = q.Now().Add(q.Delay(r.Attempts - 1))
		}
	})
	return remote.Result{ID: id, State: string(next), Reason: reason}, err
}

// Drain resumes durable work, including sends interrupted by process exit.
func (q *Queue) Drain(ctx context.Context, logf func(string, ...any)) {
	msgs, err := q.Store.All()
	if err != nil {
		logf("outbox: %v", err)
		return
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, m := range msgs {
		if m.Record.State != store.Queued && m.Record.State != store.Written && m.Record.State != store.Forwarded && m.Record.State != store.Unknown {
			continue
		}
		if q.Now().Before(m.Record.NextAttempt) {
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Go(func() {
			defer func() { <-sem }()
			if _, err := q.Attempt(ctx, m.Envelope.ID); err != nil && !errors.Is(err, store.ErrBusy) {
				logf("outbox %s: %v", m.Envelope.ID, err)
			}
		})
	}
	wg.Wait()
	q.Store.Prune(q.Now())
}

func (q *Queue) observe(c *store.Claim, result remote.Result) error {
	next := store.Forwarded
	switch result.State {
	case "read":
		next = store.Read
	case "submitted":
		next = store.Submitted
	case "expired", "undeliverable":
		next = store.Undeliverable
	case "unknown":
		next = store.Unknown
	}
	return c.Move(next, q.Now(), func(r *store.Record) {
		r.Reason, r.Proof, r.Boundary = result.Reason, result.Proof, result.Boundary
		if next == store.Forwarded {
			r.HoldReason = result.Reason
			r.NextAttempt = q.Now().Add(q.Delay(0))
		}
	})
}
