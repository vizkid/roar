// Package agy delivers to Antigravity CLI through its local agent API:
// `agy agentapi send-message`, with the credentials a bound pane recorded.
package agy

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/vizkid/roar/internal/store"
)

// DeliverTimeout bounds one `agentapi send-message` call.
var DeliverTimeout = 15 * time.Second // agy.deliver_timeout

// Status is the outcome of one `agentapi send-message` attempt.
type Status int

const (
	Delivered  Status = iota // accepted by agy; message is now read
	Rejected                 // agy refused transiently; message returned to queued
	AuthFailed               // agy rejected the CSRF token; binding is dead
	NotFound                 // conversation missing; token may still be live
	Uncertain                // call may have reached agy; message is now unknown
)

// Deliver sends one claimed, queued message to the bound conversation.
// boundary is "turn" for an agy at rest.
func Deliver(ctx context.Context, c *store.Claim, b store.AgyBinding, boundary, writer string, now func() time.Time) (Status, error) {
	// Record the write first: a crash after it must not look queued.
	t := now()
	if err := c.Move(store.Written, t, func(r *store.Record) { r.Writer, r.WrittenAt = writer, t }); err != nil {
		return Uncertain, err
	}
	ctx, cancel := context.WithTimeout(ctx, DeliverTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.Exe, "agentapi", "send-message", b.Conversation, c.Message().Render())
	cmd.Env = append(withoutAgy(os.Environ()), "ANTIGRAVITY_LS_ADDRESS="+b.Address, "ANTIGRAVITY_CSRF_TOKEN="+b.Token)
	var buf strings.Builder
	cmd.Stdout = &buf
	if err := cmd.Start(); err != nil {
		// agy never ran, so nothing was sent.
		return Rejected, c.Move(store.Queued, now(), func(r *store.Record) {
			r.Writer, r.HoldReason, r.Reason = "", "agy_rejected", "agy_start: "+err.Error()
		})
	}
	err := cmd.Wait()
	out := []byte(buf.String())
	var reply struct {
		Response struct {
			SendMessage json.RawMessage `json:"sendMessage"`
		} `json:"response"`
		Error string `json:"error"`
	}
	parsed := ctx.Err() == nil && json.Unmarshal(out, &reply) == nil
	switch {
	case parsed && len(reply.Response.SendMessage) > 0 && string(reply.Response.SendMessage) != "null":
		return Delivered, c.Move(store.Read, now(), func(r *store.Record) { r.Proof, r.Boundary = "agy_send_message", boundary })
	case parsed && reply.Error != "":
		// agy answered and sent nothing.
		st, hold := Rejected, "agy_rejected"
		switch {
		case isAuthError(reply.Error):
			st, hold = AuthFailed, "agy_token_stale"
		case isNotFoundError(reply.Error):
			st, hold = NotFound, "agy_conversation_missing"
		}
		return st, c.Move(store.Queued, now(), func(r *store.Record) {
			r.Writer, r.HoldReason, r.Reason = "", hold, reply.Error
		})
	default:
		// The call may have reached agy. Never send it again.
		reason := "agy_reply_unreadable"
		if ctx.Err() != nil {
			reason = "agy_timeout"
		} else if err != nil && len(out) == 0 {
			reason = "agy_failed: " + err.Error()
		}
		return Uncertain, c.Move(store.Unknown, now(), func(r *store.Record) { r.Reason = reason })
	}
}

// withoutAgy drops any agy credentials Roar itself inherited, so the call
// carries only the binding's.
func withoutAgy(env []string) []string {
	var out []string
	for _, kv := range env {
		if !strings.HasPrefix(kv, "ANTIGRAVITY_") {
			out = append(out, kv)
		}
	}
	return out
}
