package cli

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/config"
	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/outbox"
	"github.com/vizkid/roar/internal/store"
)

func TestDaemonResumesDurableQueueAfterCapacityClears(t *testing.T) {
	parent, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent.Limits.Messages = 1
	set := "outbox.poll=10ms,sender.connect.initial=10ms,sender.connect.max=50ms"
	env := Env{Now: time.Now, Stderr: io.Discard, Getenv: func(k string) string {
		if k == "ROAR_SET" {
			return set
		}
		return ""
	}}
	settings, _, err := config.Load(config.Options{Path: t.TempDir() + "/none", Set: set})
	if err != nil {
		t.Fatal(err)
	}
	message := func(text string) envelope.Envelope {
		return envelope.Envelope{ID: envelope.NewID(time.Now()), Kind: envelope.Inform, Text: text, From: envelope.Address{HostID: "local", Block: "block:s"}, To: envelope.Address{HostID: "local", Block: "block:r"}}
	}
	blocker := message("blocking")
	parent.Put(blocker, time.Now())
	q, err := outgoing(env, parent)
	if err != nil {
		t.Fatal(err)
	}
	e := message("survives daemon restart")
	if err := q.Put(e, nil); err != nil {
		t.Fatal(err)
	}
	if r, err := q.Attempt(t.Context(), e.ID); err != nil || r.Reason != "remote_capacity" {
		t.Fatalf("initial %+v %v", r, err)
	}
	stop, err := startOutgoing(t.Context(), env, parent, func() *config.Settings { return settings }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	c, _ := parent.Claim(blocker.ID)
	c.Move(store.Read, time.Now(), nil)
	c.Release()
	stop, err = startOutgoing(t.Context(), env, parent, func() *config.Settings { return settings }, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	eventually(t, 3*time.Second, "daemon did not retry persisted message", func() bool {
		m, err := parent.Get(e.ID)
		return err == nil && m.Envelope.Text == "survives daemon restart"
	})
}

func TestStatusReadAndWithdrawOutgoingMessage(t *testing.T) {
	h := newHarness(t)
	sender := h.pane("sender")
	target := h.pane("target")
	parent, _ := store.Open(h.home)
	queued, _ := outbox.Open(parent)
	e := envelope.Envelope{ID: envelope.NewID(time.Now()), Kind: envelope.Inform, Text: "retained outgoing body", From: envelope.Address{HostID: "here", Block: sender.block}, To: envelope.Address{HostID: "elsewhere", Block: target.block}}
	if _, err := queued.Put(e, time.Now()); err != nil {
		t.Fatal(err)
	}
	parent.RecordSent(e)
	if got := h.must(sender, "status", e.ID); !strings.Contains(got, "queued") {
		t.Fatalf("status %s", got)
	}
	if got := h.must(sender, "read", e.ID); !strings.Contains(got, "retained outgoing body") {
		t.Fatalf("read %s", got)
	}
	h.must(sender, "withdraw", e.ID)
	if m, _ := queued.Get(e.ID); m.Record.State != store.Expired {
		t.Fatalf("withdraw %+v", m.Record)
	}
}
