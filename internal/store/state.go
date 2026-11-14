package store

import "time"

// State is where a message stands. Every change is fsynced before Roar acts on it.
type State string

const (
	Queued        State = "queued"
	Written       State = "written"    // a native adapter handed it to the provider
	Accepted      State = "accepted"   // Claude recorded it as enqueued
	Read          State = "read"       // provider receipt, or the recipient marked it
	Submitting    State = "submitting" // the fallback began typing
	Submitted     State = "submitted"  // Enter sent and Rex reported the agent working
	Unknown       State = "unknown"    // an attempt ended without a result
	Expired       State = "expired"
	Undeliverable State = "undeliverable"
	Forwarded     State = "forwarded"
)

var moves = map[State][]State{
	Queued:     {Written, Submitting, Read, Expired, Undeliverable},
	Written:    {Accepted, Read, Submitted, Forwarded, Queued, Unknown, Expired, Undeliverable},
	Accepted:   {Read, Queued, Expired, Undeliverable},
	Submitting: {Submitted, Unknown},
	// Receipts settle Unknown; only an operator requeues it.
	Unknown:   {Read, Submitted, Forwarded, Undeliverable, Queued},
	Forwarded: {Read, Submitted, Undeliverable, Unknown},
}

// CanMove reports whether a message may go from one state to another.
func CanMove(from, to State) bool {
	for _, s := range moves[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Final reports whether no further delivery can happen.
func (s State) Final() bool {
	return s == Read || s == Submitted || s == Expired || s == Undeliverable
}

// Record is the mutable half of a message, replaced atomically on every change.
type Record struct {
	State     State     `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
	// Revision grows by one on every write, so a reader that sees a change
	// twice applies it once.
	Revision int64 `json:"revision,omitempty"`
	// HoldReason explains why a queued message is waiting.
	HoldReason string `json:"hold_reason,omitempty"`
	// Reason explains an expired or unknown message.
	Reason string `json:"reason,omitempty"`
	// Proof and Boundary describe a read receipt.
	Proof    string `json:"proof,omitempty"`
	Boundary string `json:"boundary,omitempty"`
	// Writer identifies the adapter process that wrote the message.
	Writer    string    `json:"writer,omitempty"`
	WrittenAt time.Time `json:"written_at,omitzero"`
	// ForegroundPID is the agent process the fallback proved ready.
	ForegroundPID int       `json:"foreground_pid,omitempty"`
	Attempts      int       `json:"attempts,omitempty"`
	NextAttempt   time.Time `json:"next_attempt,omitzero"`
	// History lists each change of state or reason, oldest first, so a
	// message held for hours shows why. It keeps the last MaxHistory.
	History []Step `json:"history,omitempty"`
}

// Step is one entry of a record's history.
type Step struct {
	At     time.Time `json:"at"`
	State  State     `json:"state"`
	Reason string    `json:"reason,omitempty"`
}

// MaxHistory bounds a record's history. A message re-held on every sweep
// changes reason rarely, so this covers days.
const MaxHistory = 32

// note appends a step when the state or the reason changed.
func (r *Record) note() {
	reason := r.HoldReason
	if reason == "" {
		reason = r.Reason
	}
	if n := len(r.History); n > 0 && r.History[n-1].State == r.State && r.History[n-1].Reason == reason {
		return
	}
	r.History = append(r.History, Step{At: r.UpdatedAt, State: r.State, Reason: reason})
	if len(r.History) > MaxHistory {
		r.History = r.History[len(r.History)-MaxHistory:]
	}
}

// DeliveryState also recognises closed-pane failures recorded by older builds.
func (r Record) DeliveryState() State {
	if r.State == Expired && (r.Reason == "recipient_closed" || r.Reason == "dead_pane") {
		return Undeliverable
	}
	return r.State
}
