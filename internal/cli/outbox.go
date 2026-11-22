package cli

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/vizkid/roar/internal/config"
	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/outbox"
	"github.com/vizkid/roar/internal/remote"
	"github.com/vizkid/roar/internal/store"
)

func outgoing(env Env, parent *store.Store) (*outbox.Queue, error) {
	st, err := outbox.Open(parent)
	if err != nil {
		return nil, err
	}
	settings, err := loadSettings(env, "")
	if err != nil {
		return nil, err
	}
	return &outbox.Queue{Store: st, Now: env.Now, Send: func(ctx context.Context, e envelope.Envelope, files map[string][]byte) (remote.Result, error) {
		if e.To.HostID == e.From.HostID {
			_, err := parent.PutWithFiles(e, env.Now(), files)
			if errors.Is(err, store.ErrLimit) {
				return remote.Result{}, remote.ErrCapacity
			}
			if err != nil {
				return remote.Result{}, err
			}
			return remote.Result{ID: e.ID, State: "queued"}, nil
		}
		return sendRemote(ctx, env, e, files)
	}, Status: func(ctx context.Context, e envelope.Envelope) (remote.Result, error) {
		if e.To.HostID == e.From.HostID {
			m, err := parent.Get(e.ID)
			if errors.Is(err, store.ErrNotFound) {
				return remote.Result{ID: e.ID, State: "missing"}, nil
			}
			if err != nil {
				return remote.Result{}, err
			}
			return remote.Result{ID: e.ID, State: string(m.Record.State), Reason: m.Record.Reason, Proof: m.Record.Proof, Boundary: m.Record.Boundary}, nil
		}
		rows, err := remoteStatus(ctx, env, e.To.Endpoint, []string{e.ID})
		if err != nil {
			return remote.Result{}, err
		}
		for _, r := range rows {
			if r.ID == e.ID {
				return remote.Result{ID: r.ID, State: r.State, Reason: r.Detail, Proof: r.Proof, Boundary: r.Boundary}, nil
			}
		}
		return remote.Result{ID: e.ID, State: "missing"}, nil
	}, Delay: func(n int) time.Duration { return settings.Backoff("sender.connect").Delay(n, rand.Float64()) }}, nil
}

func queueOutgoing(ctx context.Context, env Env, parent *store.Store, e envelope.Envelope, files map[string][]byte) (remote.Result, error) {
	q, err := outgoing(env, parent)
	if err != nil {
		return remote.Result{}, err
	}
	if err := q.Put(e, files); err != nil {
		return remote.Result{}, err
	}
	stored, err := q.Store.Get(e.ID)
	if err != nil {
		return remote.Result{}, err
	}
	if err := parent.RecordSent(stored.Envelope); err != nil {
		return remote.Result{}, err
	}
	sctx, stop := signal.NotifyContext(context.WithoutCancel(ctx), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r, err := q.Attempt(sctx, e.ID)
	if errors.Is(err, store.ErrBusy) {
		return remote.Result{ID: e.ID, State: "queued", Reason: "outgoing_transfer"}, nil
	}
	if err == nil && r.State == "forwarded" {
		rows, lookupErr := remoteStatus(ctx, env, stored.Envelope.To.Endpoint, []string{e.ID})
		if lookupErr == nil && len(rows) == 1 {
			r.State, r.Reason = rows[0].State, rows[0].Detail
		} else {
			r.State = "queued"
			r.Reason = "remote_accepted"
		}
	}
	if err == nil && r.State == "queued" && !parent.DaemonLive() {
		fmt.Fprintln(env.Stderr, "roar: outgoing message saved; automatic retries require roard (roar setup)")
	}
	return r, err
}

// startOutgoing owns its goroutine so service shutdown waits for claims to
// be released. Restart resumes durable records rather than shell processes.
func startOutgoing(ctx context.Context, env Env, st *store.Store, settings func() *config.Settings, logf func(string, ...any)) (func(), error) {
	q, err := outgoing(env, st)
	if err != nil {
		return nil, err
	}
	work, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if err := q.Store.PruneIfDue(env.Now()); err != nil {
				logf("outbox prune: %v", err)
			}
			q.Drain(work, logf)
			timer := time.NewTimer(settings().Duration("outbox.poll"))
			select {
			case <-work.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
	return func() { cancel(); <-done }, nil
}
