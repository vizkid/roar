package fallback

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/vizkid/rexkit/rex"
	"github.com/vizkid/roar/internal/agy"
	"github.com/vizkid/roar/internal/codex"
	"github.com/vizkid/roar/internal/store"
)

// codex delivers through the pane's Codex daemon while its binding is live:
// Rex still reports the bound Codex TUI, alive, in the foreground. It returns
// false when it sent nothing, so typing may follow.
func (d *Deliverer) codex(ctx context.Context, c *store.Claim) (bool, error) {
	to := c.Message().Envelope.To
	b, ok := d.Store.CodexBinding(to.Block)
	if !ok {
		return false, nil
	}
	if !d.Rex.Runs(ctx, to.Session, to.Block, b.PID, "codex") {
		return false, nil
	}
	writer := fmt.Sprintf("codex:%d:%d", os.Getpid(), time.Now().UnixNano())
	return codex.Deliver(ctx, c, b, writer, d.Now)
}

// agy delivers to a bound Antigravity pane when Rex does not report a modal
// and agy's local API reports the conversation idle. Mid-turn messages hold
// so agy's PreInvocation and PostInvocation hooks inject them safely without
// colliding with prompts. Rex status alone cannot rule out idle, because agy
// stays "working" while background timers or tasks run. Antigravity never
// falls back to terminal typing.
func (d *Deliverer) agy(ctx context.Context, c *store.Claim) (bool, error) {
	to := c.Message().Envelope.To
	b, ok := d.Store.AgyBinding(to.Block)
	if !ok {
		return false, nil
	}
	p, err := d.Rex.Process(ctx, to.Session, to.Block)
	if errors.Is(err, rex.ErrNotFound) {
		d.Store.UnbindAgy(to.Block) // the pane is gone
	}
	if err != nil {
		return false, nil // the proof reports it
	}
	if p.LastExit != nil || p.Foreground == nil || p.Foreground.Agent() != "agy" {
		d.Store.UnbindAgy(to.Block)
		return false, nil
	}
	if p.Foreground.PID != b.PID {
		d.Store.UnbindAgy(to.Block)
		_, err := d.hold(c, "unbound_agy")
		return true, err
	}
	st, err := d.Rex.ProgramStatus(ctx, to.Session, to.Block)
	if err != nil || st == nil {
		_, err := d.hold(c, "no_status")
		return true, err
	}
	if st.Owner == nil || st.Owner.PID != b.PID {
		_, err := d.hold(c, "stale_status")
		return true, err
	}
	switch st.State {
	case "idle", "done", "working":
	default:
		// A message sent behind a permission prompt or question could collide.
		_, err := d.hold(c, "modal")
		return true, err
	}
	info, err := agy.GetConversation(ctx, b.Address, b.Token, b.Conversation)
	if err != nil {
		reason := "agy_rejected"
		switch {
		case errors.Is(err, agy.ErrUnauthenticated):
			d.Store.UnbindAgy(to.Block)
			reason = "agy_token_stale"
		case errors.Is(err, agy.ErrNotFound):
			reason = "agy_conversation_missing"
		case errors.Is(err, agy.ErrUnreachable):
			reason = "agy_api_unreachable"
		}
		_, err := d.hold(c, reason)
		return true, err
	}
	switch info.RunState {
	case "RUN_STATE_IDLE":
	case "RUN_STATE_CANCELLING":
		_, err := d.hold(c, "cancelling")
		return true, err
	default:
		// Use agy_running (not busy) so roard's gap timer still rechecks when
		// a background task keeps Rex program_status stuck on working.
		_, err := d.hold(c, "agy_running")
		return true, err
	}
	writer := fmt.Sprintf("agy:%d:%d", os.Getpid(), time.Now().UnixNano())
	status, err := agy.Deliver(ctx, c, b, "turn", writer, d.Now)
	if status == agy.AuthFailed {
		d.Store.UnbindAgy(to.Block)
	}
	return true, err
}
