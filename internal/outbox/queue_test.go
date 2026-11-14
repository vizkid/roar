package outbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/remote"
	"github.com/vizkid/roar/internal/store"
)

func TestCapacitySurvivesRestartWithOriginalAttachments(t *testing.T) {
	parent, _ := store.Open(t.TempDir())
	receiver, _ := store.Open(t.TempDir())
	receiver.Limits.Messages = 1
	now := time.Now()
	message := func(text string) envelope.Envelope {
		return envelope.Envelope{ID: envelope.NewID(now), Kind: envelope.Inform, Text: text, CreatedAt: now, From: envelope.Address{HostID: "source", Block: "block:s"}, To: envelope.Address{HostID: "destination", Block: "block:r"}}
	}
	blocker := message("blocking")
	receiver.Put(blocker, now)
	data := []byte("original attachment")
	e := message("queued body")
	e.Files = []envelope.File{envelope.FileFor("report.txt", data)}
	sends := 0
	makeQueue := func() *Queue {
		st, err := Open(parent)
		if err != nil {
			t.Fatal(err)
		}
		return &Queue{Store: st, Now: func() time.Time { return now }, Delay: func(int) time.Duration { return time.Second }, Send: func(ctx context.Context, got envelope.Envelope, files map[string][]byte) (remote.Result, error) {
			sends++
			if got.ID != e.ID || got.Text != "queued body" || string(files["report.txt"]) != "original attachment" {
				t.Fatalf("changed outgoing payload: %+v %q", got, files)
			}
			if _, err := st.Get(got.ID); err != nil {
				t.Fatal("network started before persistence")
			}
			if _, err := receiver.PutWithFiles(got, now, files); errors.Is(err, store.ErrLimit) {
				return remote.Result{}, remote.ErrCapacity
			} else if err != nil {
				return remote.Result{}, err
			}
			return remote.Result{ID: got.ID, State: "queued", Reason: "busy"}, nil
		}, Status: func(ctx context.Context, e envelope.Envelope) (remote.Result, error) {
			m, err := receiver.Get(e.ID)
			return remote.Result{ID: e.ID, State: string(m.Record.State), Reason: m.Record.Reason}, err
		}}
	}
	q := makeQueue()
	if err := q.Put(e, map[string][]byte{"report.txt": data}); err != nil {
		t.Fatal(err)
	}
	data[0] = 'X'
	if r, err := q.Attempt(t.Context(), e.ID); err != nil || r.State != "queued" || r.Reason != "remote_capacity" {
		t.Fatalf("capacity %+v %v", r, err)
	}
	if _, err := receiver.Get(e.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refusal stored message: %v", err)
	}
	q = makeQueue() // A new process resumes the same disk state.
	q.Drain(t.Context(), t.Logf)
	if sends != 1 {
		t.Fatal("backoff ignored")
	}
	c, _ := receiver.Claim(blocker.ID)
	c.Move(store.Read, now, nil)
	c.Release()
	now = now.Add(2 * time.Second)
	q.Drain(t.Context(), t.Logf)
	if sends != 2 {
		t.Fatalf("automatic retry count %d", sends)
	}
	m, err := receiver.Get(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := os.ReadFile(filepath.Join(m.Dir, "files", "report.txt"))
	if err != nil || string(attachment) != "original attachment" {
		t.Fatalf("attachment %q %v", attachment, err)
	}
	q.Drain(t.Context(), t.Logf)
	if sends != 2 {
		t.Fatal("accepted message resent")
	}
	receiver.ExpireClosed(map[string]bool{}, now)
	now = now.Add(2 * time.Second)
	q.Drain(t.Context(), t.Logf)
	m, _ = q.Store.Get(e.ID)
	if m.Record.State != store.Undeliverable {
		t.Fatalf("closed recipient: %+v", m.Record)
	}
	q.Store.Prune(now.Add(30 * 24 * time.Hour))
	if m, err := q.Store.Get(e.ID); err != nil || m.Envelope.Text != "queued body" {
		t.Fatal("undeliverable body lost")
	}
}

func TestInterruptedSendChecksReceiverWithoutReplaying(t *testing.T) {
	parent, _ := store.Open(t.TempDir())
	st, _ := Open(parent)
	now := time.Now()
	e := envelope.Envelope{ID: envelope.NewID(now), Kind: envelope.Inform, Text: "hello", From: envelope.Address{HostID: "a", Block: "block:a"}, To: envelope.Address{HostID: "b", Block: "block:b"}}
	q := Queue{Store: st, Now: func() time.Time { return now }, Delay: func(int) time.Duration { return 0 }, Send: func(context.Context, envelope.Envelope, map[string][]byte) (remote.Result, error) {
		t.Fatal("interrupted send replayed")
		return remote.Result{}, nil
	}, Status: func(context.Context, envelope.Envelope) (remote.Result, error) {
		return remote.Result{ID: e.ID, State: "read", Proof: "receipt"}, nil
	}}
	q.Put(e, nil)
	c, _ := st.Claim(e.ID)
	c.Move(store.Written, now, nil)
	c.Release()
	q.Drain(t.Context(), t.Logf)
	m, _ := st.Get(e.ID)
	if m.Record.State != store.Read || m.Record.Proof != "receipt" {
		t.Fatalf("receipt not recovered: %+v", m.Record)
	}
}

func TestUncertainSendIsRetainedWithoutAutomaticReplay(t *testing.T) {
	parent, _ := store.Open(t.TempDir())
	st, _ := Open(parent)
	now := time.Now()
	sends := 0
	e := envelope.Envelope{ID: envelope.NewID(now), Kind: envelope.Inform, Text: "hello", From: envelope.Address{HostID: "a", Block: "block:a"}, To: envelope.Address{HostID: "b", Block: "block:b"}}
	q := Queue{Store: st, Now: func() time.Time { return now }, Delay: func(int) time.Duration { return 0 }, Send: func(context.Context, envelope.Envelope, map[string][]byte) (remote.Result, error) {
		sends++
		return remote.Result{}, remote.ErrUnknown
	}, Status: func(context.Context, envelope.Envelope) (remote.Result, error) {
		return remote.Result{ID: e.ID, State: "missing"}, nil
	}}
	q.Put(e, nil)
	r, err := q.Attempt(t.Context(), e.ID)
	if err != nil || r.State != "unknown" {
		t.Fatalf("uncertain %+v %v", r, err)
	}
	now = now.Add(30 * 24 * time.Hour)
	q.Drain(t.Context(), t.Logf)
	m, err := st.Get(e.ID)
	if err != nil || m.Record.State != store.Unknown || sends != 1 {
		t.Fatalf("uncertain message lost/replayed: %+v %v sends %d", m.Record, err, sends)
	}
}

func TestLostReplyRecoversLateReceiptAndReleasesCapacity(t *testing.T) {
	parent, _ := store.Open(t.TempDir())
	st, _ := Open(parent)
	st.Limits.Messages = 1
	now := time.Now()
	sends := 0
	remoteState := "missing"
	e := envelope.Envelope{ID: envelope.NewID(now), Kind: envelope.Inform, Text: "lost reply", From: envelope.Address{HostID: "a", Block: "block:a"}, To: envelope.Address{HostID: "b", Block: "block:b"}}
	q := Queue{Store: st, Now: func() time.Time { return now }, Delay: func(int) time.Duration { return 0 }, Send: func(context.Context, envelope.Envelope, map[string][]byte) (remote.Result, error) {
		sends++
		return remote.Result{}, remote.ErrUnknown
	}, Status: func(context.Context, envelope.Envelope) (remote.Result, error) {
		return remote.Result{ID: e.ID, State: remoteState, Proof: "provider_receipt"}, nil
	}}
	q.Put(e, nil)
	q.Attempt(t.Context(), e.ID)
	remoteState = "read"
	q.Drain(t.Context(), t.Logf)
	m, _ := st.Get(e.ID)
	if m.Record.State != store.Read || m.Record.Proof != "provider_receipt" || sends != 1 {
		t.Fatalf("late receipt %+v sends %d", m.Record, sends)
	}
	e.ID = envelope.NewID(now)
	if err := q.Put(e, nil); err != nil {
		t.Fatalf("receipt failed to release sender capacity: %v", err)
	}
}
