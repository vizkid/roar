package store

import (
	"errors"
	"testing"
	"time"
)

func TestClosedPaneExpiresWithoutClaimingReceipt(t *testing.T) {
	s := newStore(t)
	e := msg("block:gone", "keep the body")
	put(t, s, e)
	c, _ := s.Claim(e.ID)
	c.Move(Written, t0, func(r *Record) { r.Writer = "mcp:old" })
	c.Release()
	active := msg("block:live", "active")
	put(t, s, active)
	uncertain := msg("block:gone", "uncertain")
	put(t, s, uncertain)
	c, _ = s.Claim(uncertain.ID)
	c.Move(Submitting, t0, nil)
	c.Move(Unknown, t0, nil)
	c.Release()
	s.Limits.Messages = 3
	if _, err := s.Put(msg("block:live", "new"), t0); !errors.Is(err, ErrLimit) {
		t.Fatalf("limit %v", err)
	}
	n, err := s.ExpireClosed(map[string]bool{"block:live": true}, t0.Add(time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("expire %d %v", n, err)
	}
	m, _ := s.Get(e.ID)
	if m.Record.State != Undeliverable || m.Record.Reason != "recipient_closed" || m.Record.Proof != "" || m.Envelope.Text != "keep the body" {
		t.Fatalf("expired %+v", m)
	}
	if m, _ := s.Get(active.ID); m.Record.State != Queued {
		t.Fatal("live message changed")
	}
	if m, _ := s.Get(uncertain.ID); m.Record.State != Unknown {
		t.Fatal("uncertain message changed")
	}
	put(t, s, msg("block:live", "new"))
}

func TestSubmittedDoesNotConsumeUnreadCapacity(t *testing.T) {
	s := newStore(t)
	s.Limits.Messages = 1
	e := msg("block:r", "delivered")
	put(t, s, e)
	c, _ := s.Claim(e.ID)
	c.Move(Submitting, t0, nil)
	c.Move(Submitted, t0, nil)
	c.Release()
	put(t, s, msg("block:r", "next"))
}

func TestClosedInventoryPreservesNewerMessages(t *testing.T) {
	s := newStore(t)
	e := msg("block:new", "created after inventory began")
	if _, err := s.Put(e, t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ExpireClosed(map[string]bool{}, t0); err != nil || n != 0 {
		t.Fatalf("expired during inventory: %d %v", n, err)
	}
	m, _ := s.Get(e.ID)
	if m.Record.State != Queued {
		t.Fatalf("new message %+v", m.Record)
	}
}

func TestPrunePreservesClosedPaneFailuresAndLegacyRecords(t *testing.T) {
	for _, state := range []State{Expired, Undeliverable} {
		s := newStore(t)
		e := msg("block:closed", "recoverable body")
		put(t, s, e)
		c, _ := s.Claim(e.ID)
		if err := c.Move(state, t0, func(r *Record) { r.Reason = "recipient_closed" }); err != nil {
			t.Fatal(err)
		}
		c.Release()
		if err := s.Prune(t0.Add(30 * 24 * time.Hour)); err != nil {
			t.Fatal(err)
		}
		m, err := s.Get(e.ID)
		if err != nil || m.Envelope.Text != "recoverable body" || m.Record.DeliveryState() != Undeliverable {
			t.Fatalf("lost closed-pane failure: %+v %v", m, err)
		}
	}
}
