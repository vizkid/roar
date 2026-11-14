package roard

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/store"
)

func TestCapacityRetriesAfterClosedPaneCleanup(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.Limits.Messages = 1
	message := func(block string) envelope.Envelope {
		return envelope.Envelope{
			ID: envelope.NewID(time.Now()), From: envelope.Address{HostID: "other", Block: "block:sender"},
			To: envelope.Address{HostID: "here", Block: block}, Kind: envelope.Inform, Text: "hello", CreatedAt: time.Now(),
		}
	}
	old := message("block:closed")
	if _, err := st.Put(old, time.Now()); err != nil {
		t.Fatal(err)
	}
	calls := 0
	s := server{ctx: t.Context(), d: Deps{Store: st, HostID: "here", ExpireClosed: func(_ctx context.Context) error {
		calls++
		_, err := st.ExpireClosed(map[string]bool{"block:active": true}, time.Now())
		return err
	}}}
	fresh := message("block:active")
	raw, _ := json.Marshal(fresh)
	result := s.store("job", raw, nil)
	if result.Error != nil || calls != 1 || len(result.Rows) != 1 || result.Rows[0].State != "queued" {
		t.Fatalf("result %+v calls %d", result, calls)
	}
	if m, _ := st.Get(old.ID); m.Record.State != store.Undeliverable || m.Record.Proof != "" {
		t.Fatalf("old message %+v", m.Record)
	}
}
