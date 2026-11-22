package claude

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/store"
)

// deliverer writes queued messages as channel notifications and turns
// transcript records into receipts.
type deliverer struct {
	cfg          Config
	w            *writer
	path         string
	offset       int64
	partial      []byte
	removed      map[string]time.Time // remove records still inside the grace period
	inboxChanged store.InboxStamp
	inboxScanned time.Time
	queued       []store.Message
	request      time.Time // when the last request was written
}

func newDeliverer(cfg Config, w *writer) *deliverer {
	return &deliverer{cfg: cfg, w: w, removed: map[string]time.Time{}}
}

func (d *deliverer) run(ctx context.Context) {
	d.scan(true)
	d.recover()
	t := time.NewTicker(d.cfg.Poll)
	defer t.Stop()
	for {
		d.scan(false)
		d.settleRemoved()
		d.deliver(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// recover settles messages an earlier adapter left in flight. Records from
// the transcript were applied by the first scan; whatever is still written
// or accepted by another writer is replayed, because a changed writer means
// Claude's queue for it is gone.
func (d *deliverer) recover() {
	msgs, _ := d.cfg.Store.Unfinished(d.cfg.Block)
	for _, m := range msgs {
		s := m.Record.State
		if (s == store.Written || s == store.Accepted) && m.Record.Writer != d.cfg.Writer {
			d.move(m.Envelope.ID, store.Queued, func(r *store.Record) { r.Reason = "writer_changed" })
		}
	}
}

func (d *deliverer) deliver(ctx context.Context) {
	changed, err := d.cfg.Store.InboxStamp(d.cfg.Block)
	now := d.cfg.Now()
	// Rescan occasionally for requeues made by older Roar builds or a
	// process that stopped before it could update the queue marker.
	if err != nil || d.inboxScanned.IsZero() || !changed.Equal(d.inboxChanged) || now.Sub(d.inboxScanned) >= 30*time.Second {
		msgs, err := d.cfg.Store.Unfinished(d.cfg.Block)
		if err != nil {
			return
		}
		d.inboxChanged, d.inboxScanned = changed, now
		d.queued = d.queued[:0]
		for _, m := range msgs {
			if m.Record.State == store.Queued {
				d.queued = append(d.queued, m)
			}
		}
	}
	pending := d.queued[:0]
	for _, m := range d.queued {
		if m.Envelope.Kind == envelope.Request {
			// A request that lands mid-turn reaches the model as untrusted
			// information, so wait until Claude is at rest. Rest seen before
			// the last request does not count: that request's turn may not
			// have been reported yet.
			st, err := d.cfg.AgentStatus(ctx)
			fresh := !st.At.Before(d.request) || d.cfg.Now().Sub(d.request) > RequestGap
			if err != nil || (st.State != "idle" && st.State != "done") || !fresh {
				if d.hold(m, "busy") {
					m.Record.HoldReason = "busy"
					pending = append(pending, m)
				}
				continue
			}
			d.request = d.cfg.Now()
		}
		if !d.write(m) {
			pending = append(pending, m)
		}
	}
	clear(d.queued[len(pending):])
	d.queued = pending
}

func (d *deliverer) hold(m store.Message, reason string) bool {
	if m.Record.HoldReason == reason {
		return true
	}
	c, err := d.cfg.Store.Claim(m.Envelope.ID)
	if err != nil {
		return !errors.Is(err, store.ErrNotFound)
	}
	defer c.Release()
	if c.Message().Record.State != store.Queued {
		return false
	}
	if err := c.Move(store.Queued, d.cfg.Now(), func(r *store.Record) { r.HoldReason = reason }); err != nil {
		fmt.Fprintf(d.cfg.Log, "roar mcp: %v\n", err)
	}
	return true
}

func (d *deliverer) write(m store.Message) bool {
	c, err := d.cfg.Store.Claim(m.Envelope.ID)
	if err != nil {
		return errors.Is(err, store.ErrNotFound)
	}
	defer c.Release()
	if c.Message().Record.State != store.Queued {
		return true
	}
	e := c.Message().Envelope
	line, err := notification(c.Message().Render(), map[string]string{"id": e.ID, "sender": envelope.Sanitize(e.From.Label)})
	if err != nil {
		fmt.Fprintf(d.cfg.Log, "roar mcp: %s: %v\n", e.ID, err)
		return false
	}
	// Record the write first: a crash after the write must not look queued.
	now := d.cfg.Now()
	if err := c.Move(store.Written, now, func(r *store.Record) { r.Writer, r.WrittenAt = d.cfg.Writer, now }); err != nil {
		return false
	}
	if err := d.w.line(line); err != nil {
		fmt.Fprintf(d.cfg.Log, "roar mcp: writing %s: %v\n", e.ID, err)
	}
	return true
}

// scan reads new transcript lines. A changed path (after /clear) starts the
// new file from the beginning.
func (d *deliverer) scan(fromStart bool) {
	path, err := d.cfg.Transcript()
	if err != nil {
		return
	}
	if path != d.path || fromStart {
		d.path, d.offset, d.partial = path, 0, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(d.offset, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReader(f)
	for {
		chunk, err := r.ReadBytes('\n')
		d.offset += int64(len(chunk))
		if errors.Is(err, io.EOF) {
			d.partial = append(d.partial, chunk...)
			return
		}
		if err != nil {
			return
		}
		line := append(d.partial, chunk...)
		d.partial = nil
		if ev, ok := ParseEvent(line); ok {
			d.apply(ev)
		}
	}
}

func (d *deliverer) apply(ev Event) {
	m, err := d.cfg.Store.Get(ev.ID)
	if err != nil || m.Envelope.To.Block != d.cfg.Block {
		return
	}
	// Ignore records older than the write they would answer.
	if ev.At.Before(m.Record.WrittenAt.Truncate(time.Millisecond)) {
		return
	}
	switch ev.Kind {
	case KindAccepted:
		if m.Record.State == store.Written {
			d.move(ev.ID, store.Accepted, nil)
		}
	case KindRemoved:
		if m.Record.State == store.Written || m.Record.State == store.Accepted {
			d.removed[ev.ID] = d.cfg.Now()
		}
	case KindReceivedTurn, KindReceivedMidTurn:
		boundary := "turn"
		if ev.Kind == KindReceivedMidTurn {
			boundary = "mid_turn"
		}
		if m.Record.State == store.Written || m.Record.State == store.Accepted {
			d.move(ev.ID, store.Read, func(r *store.Record) { r.Proof, r.Boundary = "claude_transcript", boundary })
		}
		delete(d.removed, ev.ID)
	}
}

// settleRemoved requeues a removed message that got no receipt within the
// grace period. A receipt can follow its remove record by a moment.
func (d *deliverer) settleRemoved() {
	for id, at := range d.removed {
		if d.cfg.Now().Sub(at) < d.cfg.Grace {
			continue
		}
		delete(d.removed, id)
		d.scan(false)
		if m, err := d.cfg.Store.Get(id); err == nil && m.Record.State != store.Read {
			d.move(id, store.Queued, func(r *store.Record) { r.Reason = "removed_without_receipt" })
		}
	}
}

func (d *deliverer) move(id string, to store.State, edit func(*store.Record)) {
	c, err := d.cfg.Store.Claim(id)
	if err != nil {
		return
	}
	defer c.Release()
	if c.Message().Record.State == to && edit == nil {
		return
	}
	if err := c.Move(to, d.cfg.Now(), edit); err != nil {
		fmt.Fprintf(d.cfg.Log, "roar mcp: %v\n", err)
	}
}
