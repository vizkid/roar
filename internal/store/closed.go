package store

import (
	"errors"
	"time"
)

// ExpireClosed expires undelivered messages after a complete pane inventory.
// Pass the inventory start time so messages created during it stay intact.
// Uncertain attempts stay unresolved; closure does not prove receipt.
func (s *Store) ExpireClosed(live map[string]bool, now time.Time) (int, error) {
	eligible := func(r Record) bool {
		return (r.State == Queued || r.State == Written || r.State == Accepted) && !r.UpdatedAt.After(now)
	}
	all, err := s.allWhere(eligible)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range all {
		if live[m.Envelope.To.Block] {
			continue
		}
		c, err := s.Claim(m.Envelope.ID)
		if errors.Is(err, ErrBusy) || errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return n, err
		}
		if eligible(c.Message().Record) {
			err = c.Move(Undeliverable, now, func(r *Record) { r.Reason = "recipient_closed" })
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
