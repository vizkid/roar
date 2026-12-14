package fallback

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/agenttest"
	"github.com/vizkid/roar/internal/store"
)

// agyPane starts the test agent as agy with its fake agent API, and binds
// the pane the way `roar bind agy` would. The test agent accepts C1 with T1.
func (f *fixture) agyPane(conv, token string, pid int) (*agenttest.Agent, string) {
	f.t.Helper()
	api := f.t.TempDir()
	a := agenttest.Start(f.t, f.rex, f.bin, "agy", "TESTAGENT_API="+api)
	var addr string
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if b, err := os.ReadFile(filepath.Join(api, "addr")); err == nil && strings.TrimSpace(string(b)) != "" {
			addr = strings.TrimSpace(string(b))
			break
		}
	}
	if addr == "" {
		f.t.Fatal("testagent agy API did not publish addr")
	}
	p, err := f.rex.Process(f.t.Context(), a.Session, a.Block)
	if err != nil || p.Foreground == nil {
		f.t.Fatal(err)
	}
	if pid == 0 {
		pid = p.Foreground.PID
	}
	b := store.AgyBinding{Conversation: conv, Address: addr, Token: token, Exe: filepath.Join(f.bin, "agy"), Session: a.Session, PID: pid}
	if err := f.st.BindAgy(a.Block, b); err != nil {
		f.t.Fatal(err)
	}
	return a, api
}

// received waits for n prompts: the agent API hands messages over on its own time.
func received(a *agenttest.Agent, n int) []string {
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end) && len(a.Submitted()) < n; {
		time.Sleep(50 * time.Millisecond)
	}
	return a.Submitted()
}

func (f *fixture) record(id string) store.Record {
	m, _ := f.st.Get(id)
	return m.Record
}

func TestAgyIdleIsTurn(t *testing.T) {
	f := setup(t)
	a, _ := f.agyPane("C1", "T1", 0)
	e := f.queue(a.Session, a.Block, "first line\nsecond line")
	want(t, f.attempt(e.ID), store.Read, "")
	if got := received(a, 1); len(got) != 1 || got[0] != e.Render() {
		t.Fatalf("agy received %q, want %q", agenttest.Joined(got), e.Render())
	}
	if r := f.record(e.ID); r.Proof != "agy_send_message" || r.Boundary != "turn" {
		t.Fatalf("record %+v", r)
	}
}

// Mid-turn messages hold for agy's PreInvocation/PostInvocation hooks rather
// than calling agentapi or typing.
func TestAgyWorkingHoldsForHooks(t *testing.T) {
	f := setup(t)
	a, _ := f.agyPane("C1", "T1", 0)
	a.Control("working")
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "agy_running")
	if got := a.Submitted(); len(got) != 0 {
		t.Fatalf("delivered mid-turn instead of holding for hooks: %q", agenttest.Joined(got))
	}
}

// Background timers keep Rex program_status on working even while GetConversation
// reports RUN_STATE_IDLE. Roar delivers natively in that state.
func TestAgyWorkingWithIdleRunStateDelivers(t *testing.T) {
	f := setup(t)
	a, api := f.agyPane("C1", "T1", 0)
	a.Control("working")
	if err := os.WriteFile(filepath.Join(api, "run_state"), []byte("RUN_STATE_IDLE"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Read, "")
	if got := received(a, 1); len(got) != 1 || got[0] != e.Render() {
		t.Fatalf("agy received %q, want %q", agenttest.Joined(got), e.Render())
	}
	if r := f.record(e.ID); r.Proof != "agy_send_message" || r.Boundary != "turn" {
		t.Fatalf("record %+v", r)
	}
}

// Idle in Rex while GetConversation reports cancelling or running holds and keeps the binding.
func TestAgyRunStateGatesIdleDelivery(t *testing.T) {
	f := setup(t)
	a, api := f.agyPane("C1", "T1", 0)
	os.WriteFile(filepath.Join(api, "run_state"), []byte("RUN_STATE_CANCELLING"), 0o600)
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "cancelling")
	os.WriteFile(filepath.Join(api, "run_state"), []byte("RUN_STATE_RUNNING"), 0o600)
	want(t, f.attempt(e.ID), store.Queued, "agy_running")
	if _, ok := f.st.AgyBinding(a.Block); !ok {
		t.Fatal("binding deleted on non-idle runState")
	}
}

// A message sent behind a permission prompt or question could collide.
func TestAgyModalHolds(t *testing.T) {
	f := setup(t)
	a, _ := f.agyPane("C1", "T1", 0)
	a.Control("blocked")
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "modal")
	if got := a.Submitted(); len(got) != 0 {
		t.Fatalf("delivered behind a prompt: %q", agenttest.Joined(got))
	}
}

// A stale token unbinds and holds, never falling back to typing.
func TestAgyBadTokenUnbindsAndHolds(t *testing.T) {
	f := setup(t)
	a, _ := f.agyPane("C1", "stale", 0)
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "agy_token_stale")
	if _, ok := f.st.AgyBinding(a.Block); ok {
		t.Fatal("stale-token binding kept")
	}
	if got := a.Submitted(); len(got) != 0 {
		t.Fatalf("typed into agy after auth failure: %q", agenttest.Joined(got))
	}
}

// A missing conversation or transient rejection holds and keeps the binding.
func TestAgyTransientRejectAndNotFoundKeepBinding(t *testing.T) {
	f := setup(t)
	a, api := f.agyPane("C1", "T1", 0)
	os.WriteFile(filepath.Join(api, "reject"), nil, 0o600)
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "agy_rejected")
	if _, ok := f.st.AgyBinding(a.Block); !ok {
		t.Fatal("transient reject deleted binding")
	}
	a2, _ := f.agyPane("C-old", "T1", 0)
	e2 := f.queue(a2.Session, a2.Block, "hello")
	want(t, f.attempt(e2.ID), store.Queued, "agy_conversation_missing")
	if _, ok := f.st.AgyBinding(a2.Block); !ok {
		t.Fatal("missing conversation deleted binding")
	}
}

// A reply Roar cannot read may follow a delivery. Never send twice.
func TestAgyGarbledIsUnknown(t *testing.T) {
	f := setup(t)
	a, api := f.agyPane("C1", "T1", 0)
	if err := os.WriteFile(filepath.Join(api, "garble"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Unknown, "agy_reply_unreadable")
	if got := received(a, 1); len(got) != 1 {
		t.Fatalf("agy received %q", agenttest.Joined(got))
	}
}

// A binding from an agy that has exited holds a dead token. It is deleted,
// and the message holds as unbound_agy without typing.
func TestAgyDeadBindingDeletedAndHoldsUnbound(t *testing.T) {
	f := setup(t)
	a, _ := f.agyPane("C1", "T1", 1)
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "unbound_agy")
	if _, ok := f.st.AgyBinding(a.Block); ok {
		t.Fatal("dead binding kept")
	}
	if got := a.Submitted(); len(got) != 0 {
		t.Fatalf("typed into unbound agy: %q", agenttest.Joined(got))
	}
}

// Without a binding, an agy pane holds as unbound_agy rather than typing.
func TestAgyUnboundNeverTypes(t *testing.T) {
	f := setup(t)
	a := agenttest.Start(t, f.rex, f.bin, "agy")
	e := f.queue(a.Session, a.Block, "hello")
	want(t, f.attempt(e.ID), store.Queued, "unbound_agy")
	if got := a.Submitted(); len(got) != 0 {
		t.Fatalf("typed into unbound agy: %q", agenttest.Joined(got))
	}
}
