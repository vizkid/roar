package remote

import (
	"errors"
	"testing"
	"time"

	"github.com/vizkid/rexkit/rexctl"
	"github.com/vizkid/roar/internal/roard"
	"github.com/vizkid/roar/internal/store"
)

func TestCapacityRefusalIsRetryableAndDoesNotStore(t *testing.T) {
	f := startRoard(t, func(st *store.Store) roard.Delivery { return leaveQueued{} })
	f.st.Limits.Messages = 1
	blocker := peerEnvelope("blocker")
	if _, err := f.st.Put(blocker, time.Now()); err != nil {
		t.Fatal(err)
	}
	p := f.peer(t, "")
	waitRoard(t, p)
	e := peerEnvelope("retry this")
	if _, err := p.Send(t.Context(), e, nil); !errors.Is(err, ErrCapacity) {
		t.Fatalf("capacity returned %v", err)
	}
	if _, err := f.st.Get(e.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("refused message stored: %v", err)
	}
	c, _ := f.st.Claim(blocker.ID)
	c.Move(store.Read, time.Now(), nil)
	c.Release()
	if _, err := p.Send(t.Context(), e, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.Get(e.ID); err != nil {
		t.Fatal("retry missing", err)
	}
}

func TestCapacityClassificationKeepsOtherRefusalsPermanent(t *testing.T) {
	for _, c := range []struct {
		code, message string
		want          bool
	}{
		{"refused", "limit_exceeded: host would hold 1001 unread messages", true},
		{"capacity", "full", true},
		{"refused", "wrong_host: not here", false},
		{"bad_request", "limit_exceeded: invalid input", false},
	} {
		if got := capacity(&rexctl.Error{Code: c.code, Message: c.message}); got != c.want {
			t.Fatalf("%+v: %v", c, got)
		}
	}
}
