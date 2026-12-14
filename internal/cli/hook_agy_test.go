package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/store"
)

func (h *harness) hookAgy(vars map[string]string, stdin string) (int, string) {
	var out bytes.Buffer
	vars["ROAR_HOME"] = h.home
	code := Main([]string{"hook", "agy"}, Env{
		Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &out,
		Getenv: func(k string) string { return vars[k] },
		Now:    time.Now, Rex: h.rex,
	})
	return code, out.String()
}

func TestHookAgyOutsideOrInheritedPaneIsNoop(t *testing.T) {
	h := newHarness(t)
	p := h.pane("agyhook")
	in := `{"hookEventName":"SessionStart","conversationId":"C1"}`
	for _, vars := range []map[string]string{
		{},
		{"REX_SESSION": p.session, "REX_BLOCK": p.block},
	} {
		code, out := h.hookAgy(vars, in)
		if code != 0 || strings.TrimSpace(out) != "{}" {
			t.Fatalf("vars %v: exit %d, out %q", vars, code, out)
		}
	}
	code, out := h.hookAgy(map[string]string{}, `{"hookEventName":"Stop","conversationId":"C1"}`)
	if code != 0 || !strings.Contains(out, `"decision":"allow"`) {
		t.Fatalf("stop outside pane: exit %d, out %q", code, out)
	}
}

func TestHookAgyUnboundPromptsOnceAndSkipsBindSkill(t *testing.T) {
	h := newHarness(t)
	script := `
printf '{"hookEventName":"SessionStart","conversationId":"C1","lastUserInput":"/roar-bind"}' | "$ROAR" hook agy > "$OUT.skip"
printf '{"hookEventName":"SessionStart","conversationId":"C1","lastUserInput":"hello"}' | "$ROAR" hook agy > "$OUT.first"
printf '{"hookEventName":"SessionStart","conversationId":"C2","lastUserInput":"again"}' | "$ROAR" hook agy > "$OUT.second"
touch "$OUT.done"
`
	_, out, _ := h.fakeAgy(script, nil)
	waitFile(t, out+".done")
	if got := readTrim(t, out+".skip"); got != "{}" {
		t.Fatalf("skip /roar-bind: %s", got)
	}
	if got := readTrim(t, out+".first"); !strings.Contains(got, "roar bind agy") || !strings.Contains(got, "BypassSandbox") {
		t.Fatalf("first unbound reminder: %s", got)
	}
	if got := readTrim(t, out+".second"); got != "{}" {
		t.Fatalf("second SessionStart repeated reminder: %s", got)
	}
}

func TestHookAgyDeliversReconcilesSubagentsAndConversationSwitch(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	transcript := filepath.Join(dir, "transcript_full.jsonl")
	os.WriteFile(transcript, nil, 0o600)
	// Script waits for trigger files to step through bind -> PreInvocation -> subagent -> PostInvocation -> switch -> Stop.
	script := `
"$ROAR" bind agy > "$OUT.bind" 2>&1
touch "$OUT.bound"
while [ ! -f "$OUT.go1" ]; do sleep 0.05; done
printf '{"hookEventName":"PreInvocation","conversationId":"sub-1","transcriptPath":"%s"}' "$TRANSCRIPT" | "$ROAR" hook agy > "$OUT.sub"
printf '{"hookEventName":"PreInvocation","conversationId":"C1","transcriptPath":"%s"}' "$TRANSCRIPT" | "$ROAR" hook agy > "$OUT.pre"
touch "$OUT.step1"
while [ ! -f "$OUT.go2" ]; do sleep 0.05; done
printf '{"hookEventName":"PostInvocation","conversationId":"C1","transcriptPath":"%s"}' "$TRANSCRIPT" | "$ROAR" hook agy > "$OUT.post"
touch "$OUT.step2"
while [ ! -f "$OUT.go3" ]; do sleep 0.05; done
printf '{"hookEventName":"Stop","conversationId":"C1","transcriptPath":"%s"}' "$TRANSCRIPT" | "$ROAR" hook agy > "$OUT.stop"
printf '{"hookEventName":"SessionStart","conversationId":"C2","transcriptPath":"%s"}' "$TRANSCRIPT" | "$ROAR" hook agy > "$OUT.switch"
touch "$OUT.step3"
`
	p, out, _ := h.fakeAgy(script, map[string]string{"TRANSCRIPT": transcript})
	waitFile(t, out+".bound")
	st, err := store.Open(h.home)
	if err != nil {
		t.Fatal(err)
	}
	putMsg := func(id, body string) envelope.Envelope {
		e := envelope.Envelope{
			ID: id, From: envelope.Address{HostID: "h", Session: "s", Block: "block:from", Label: "from"},
			To: envelope.Address{HostID: "h", Session: p.session, Block: p.block}, Kind: envelope.Request, Text: body, CreatedAt: time.Now(),
		}
		if _, err := st.Put(e, time.Now()); err != nil {
			t.Fatal(err)
		}
		return e
	}
	e1 := putMsg(envelope.NewID(time.Now()), "first hook msg")
	e2 := putMsg(envelope.NewID(time.Now().Add(time.Millisecond)), "second hook msg")
	os.WriteFile(out+".go1", nil, 0o600)
	waitFile(t, out+".step1")

	// Subagent must get {} and not steal e1.
	if got := readTrim(t, out+".sub"); got != "{}" {
		t.Fatalf("subagent hook got %s", got)
	}
	var pre agyHookOutput
	if err := json.Unmarshal([]byte(readTrim(t, out+".pre")), &pre); err != nil {
		t.Fatalf("pre json: %v", err)
	}
	if len(pre.InjectSteps) != 1 || !strings.Contains(pre.InjectSteps[0].UserMessage, e1.ID) || pre.TerminationBehavior != "" {
		t.Fatalf("pre output = %+v", pre)
	}
	if m, _ := st.Get(e1.ID); m.Record.State != store.Written {
		t.Fatalf("e1 state = %s, want written", m.Record.State)
	}

	// Simulate agy writing e1 into transcript_full.jsonl before PostInvocation.
	line, _ := json.Marshal(map[string]any{
		"step_index": 2, "source": "SYSTEM_SDK", "type": "USER_INPUT", "status": "DONE",
		"content": "<USER_REQUEST>\n" + e1.Render() + "\n</USER_REQUEST>",
	})
	os.WriteFile(transcript, append(line, '\n'), 0o600)
	os.WriteFile(out+".go2", nil, 0o600)
	waitFile(t, out+".step2")

	// PostInvocation confirms e1 as read and injects e2 with force_continue.
	if m, _ := st.Get(e1.ID); m.Record.State != store.Read || m.Record.Proof != "agy_hook" || m.Record.Boundary != "mid_turn" {
		t.Fatalf("e1 after post = %+v", m.Record)
	}
	var post agyHookOutput
	if err := json.Unmarshal([]byte(readTrim(t, out+".post")), &post); err != nil {
		t.Fatalf("post json: %v", err)
	}
	if len(post.InjectSteps) != 1 || !strings.Contains(post.InjectSteps[0].UserMessage, e2.ID) || post.TerminationBehavior != "force_continue" {
		t.Fatalf("post output = %+v", post)
	}

	// Simulate Stop firing without e2 ever reaching transcript -> e2 returns to queued
	// and Stop wakes roard for the pane. Clear earlier notify marks first.
	_, _ = st.TakeNotified()
	os.WriteFile(out+".go3", nil, 0o600)
	waitFile(t, out+".step3")
	if m, _ := st.Get(e2.ID); m.Record.State != store.Queued || m.Record.Writer != "" {
		t.Fatalf("e2 after stop without receipt = %+v", m.Record)
	}
	ids, err := st.TakeNotified()
	if err != nil || !strings.Contains(strings.Join(ids, ","), e2.ID) {
		t.Fatalf("notify marks after stop = %v (%v), want %s", ids, err, e2.ID)
	}
	if b, ok := st.AgyBinding(p.block); !ok || b.Conversation != "C2" {
		t.Fatalf("binding after /new switch = %+v (%v), want C2", b, ok)
	}
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", path)
}

func readTrim(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}
