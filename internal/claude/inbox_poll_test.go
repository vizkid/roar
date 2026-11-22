package claude

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/store"
)

func TestInboxPollSkipsHistoryAndPicksUpRequeues(t *testing.T) {
	st := newStore(t)
	now := time.Now()
	d := newDeliverer(Config{Store: st, Block: block, Now: func() time.Time { return now }, Log: io.Discard, Writer: "test"}, &writer{out: io.Discard})
	id := put(t, st, envelope.Inform)
	d.deliver(t.Context())
	waitState(t, st, id, store.Written)

	firstScan := d.inboxScanned
	now = now.Add(time.Second)
	d.deliver(t.Context())
	if d.inboxScanned != firstScan {
		t.Fatal("unchanged inbox was scanned again")
	}

	c, err := st.Claim(id)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Move(store.Queued, now, nil)
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	d.deliver(t.Context())
	waitState(t, st, id, store.Written)
	if d.inboxScanned != now {
		t.Fatal("requeue did not wake the next poll")
	}
}

func TestRequestWaitsForRest(t *testing.T) {
	st := newStore(t)
	f := startAdapter(t, st, []string{"claude", ChannelArg}, "w1")
	f.setStatus("working")
	f.initialize()
	id := put(t, st, envelope.Request)
	deadline := time.Now().Add(5 * time.Second)
	for {
		m, err := st.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if m.Record.State != store.Queued {
			t.Fatalf("request left the queue while working: %s", m.Record.State)
		}
		if m.Record.HoldReason == "busy" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hold reason %q", m.Record.HoldReason)
		}
		time.Sleep(20 * time.Millisecond)
	}
	f.setStatus("done")
	if noteID(f.note(3*time.Second)) != id {
		t.Fatal("request not written once at rest")
	}
}

func BenchmarkIdleInboxHistory(b *testing.B) {
	st, err := store.Open(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	for i := range 1000 {
		dir := filepath.Join(st.Root(), "box", block, time.Unix(int64(i), 0).Format("150405"))
		if err := os.MkdirAll(dir, 0700); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"state":"read"}`), 0600); err != nil {
			b.Fatal(err)
		}
	}
	b.Run("full_scan", func(b *testing.B) {
		for b.Loop() {
			if _, err := st.Unfinished(block); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("unchanged_inbox", func(b *testing.B) {
		d := newDeliverer(Config{Store: st, Block: block, Now: time.Now}, nil)
		ctx := context.Background()
		d.deliver(ctx)
		for b.Loop() {
			d.deliver(ctx)
		}
	})
}
