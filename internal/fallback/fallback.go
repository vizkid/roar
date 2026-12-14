// Package fallback runs the delivery pass every command shares. It delivers
// natively to a Codex pane with a live binding, and otherwise types into a
// Rex pane, but only after the readiness proof says the agent's composer is
// empty.
package fallback

import (
	"context"
	"errors"
	"time"

	"github.com/vizkid/rexkit/rex"
	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/ready"
	"github.com/vizkid/roar/internal/store"
)

// SubmitWait is how long to wait for the agent to start a turn after Enter.
var SubmitWait = 5 * time.Second // delivery.submit_wait

// Deliverer runs fallback attempts against one host's store and Rex server.
type Deliverer struct {
	Store *store.Store
	Rex   rex.Client
	Now   func() time.Time
}

// Outcome is where an attempt left a message.
type Outcome struct {
	ID     string      `json:"id"`
	State  store.State `json:"state"`
	Reason string      `json:"reason,omitempty"`
}

// Attempt tries to deliver one queued message, natively or by typing. A
// message another process is handling, or one not queued, is left alone.
func (d *Deliverer) Attempt(ctx context.Context, id string) (Outcome, error) {
	c, err := d.Store.Claim(id)
	if errors.Is(err, store.ErrBusy) {
		return Outcome{ID: id, State: store.Queued, Reason: "claimed_elsewhere"}, nil
	}
	if err != nil {
		return Outcome{ID: id}, err
	}
	defer c.Release()
	m := c.Message()
	if m.Record.State != store.Queued {
		return outcome(m), nil
	}
	to := m.Envelope.To
	// One attempt per pane at a time, from the proof through submission.
	pane, err := d.Store.LockPane(to.Block)
	if errors.Is(err, store.ErrBusy) {
		return d.hold(c, "pane_busy")
	}
	if err != nil {
		return outcome(m), err
	}
	defer pane.Release()
	if d.Store.AdapterLive(to.Block) {
		return d.hold(c, "native_adapter")
	}
	if handled, err := d.codex(ctx, c); handled || err != nil {
		return outcome(c.Message()), err
	}
	if handled, err := d.agy(ctx, c); handled || err != nil {
		return outcome(c.Message()), err
	}
	r, p := ready.ProbeProcess(ctx, d.Rex, to.Session, to.Block, 0)
	switch {
	case r.Verdict == ready.Refuse && r.Reason == "dead_pane":
		err := c.Move(store.Undeliverable, d.Now(), func(rec *store.Record) { rec.Reason = r.Reason })
		return outcome(c.Message()), err
	case p.LastExit == nil && p.Foreground != nil && p.Foreground.Agent() == "agy":
		// Antigravity never uses typed fallback.
		return d.hold(c, "unbound_agy")
	case r.Verdict != ready.Empty:
		// A pane running something else may start an agent later, and its
		// user can still read the message with `roar inbox`.
		return d.hold(c, r.Reason)
	}
	return d.typeMessage(ctx, c, r)
}

func (d *Deliverer) hold(c *store.Claim, reason string) (Outcome, error) {
	m := c.Message()
	if m.Record.HoldReason != reason {
		if err := c.Move(store.Queued, d.Now(), func(r *store.Record) { r.HoldReason = reason }); err != nil {
			return outcome(m), err
		}
	}
	return outcome(c.Message()), nil
}

// typeMessage pastes the message, re-checks the agent, presses Enter, and
// waits for the agent to start a turn. Once text is pasted, any surprise
// ends in unknown: the composer may now hold our text, and nothing may
// type again until an operator settles it.
func (d *Deliverer) typeMessage(ctx context.Context, c *store.Claim, proof ready.Result) (Outcome, error) {
	pid, agent := proof.PID, proof.Agent
	m := c.Message()
	to := m.Envelope.To
	now := d.Now()
	err := c.Move(store.Submitting, now, func(r *store.Record) {
		r.ForegroundPID, r.WrittenAt = pid, now
		r.Attempts++
	})
	if err != nil {
		return outcome(m), err
	}
	unknown := func(reason string) (Outcome, error) {
		err := c.Move(store.Unknown, d.Now(), func(r *store.Record) { r.Reason = reason })
		return outcome(c.Message()), err
	}
	text := envelope.TerminalSafe(m.Render())
	if err := d.Rex.Paste(ctx, to.Session, to.Block, text); err != nil {
		return unknown("paste_failed")
	}
	if proof.MidTurn() && !d.pasteShown(ctx, to.Session, to.Block, agent, text) {
		return unknown("paste_not_seen")
	}
	if r := ready.Status(ctx, d.Rex, to.Session, to.Block, pid); r.Verdict != ready.Empty {
		return unknown("changed_before_enter")
	}
	enterAt := time.Now()
	if err := d.Rex.SendKey(ctx, to.Session, to.Block, "enter"); err != nil {
		return unknown("enter_failed")
	}
	submitProof := d.submitted(ctx, to.Session, to.Block, pid, agent, enterAt, proof.MidTurn())
	if submitProof == "" {
		return unknown("no_turn_started")
	}
	err = c.Move(store.Submitted, d.Now(), func(r *store.Record) { r.Proof = submitProof })
	return outcome(c.Message()), err
}

func outcome(m store.Message) Outcome {
	reason := m.Record.HoldReason
	if reason == "" {
		reason = m.Record.Reason
	}
	return Outcome{ID: m.Envelope.ID, State: m.Record.State, Reason: reason}
}
