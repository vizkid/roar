package ready

import (
	"encoding/json"
	"testing"
)

func TestClaudeBackgroundShell(t *testing.T) {
	var reports []programReport
	if err := json.Unmarshal([]byte(`[{"id":"task","state":"working"},{"state":"working","effective_app":"claude-code","msg":"1 shell still running","updated_at":"2026-12-12T22:51:50.995416+08:00","owner":{"pid":100,"name":"2.1.311"}}]`), &reports); err != nil {
		t.Fatal(err)
	}
	if rootStatus(reports[:1]) != nil {
		t.Fatal("task counted as root")
	}
	got := rootStatus(reports)
	if got.State != "done" || got.Owner.PID != 100 || got.UpdatedAt.IsZero() {
		t.Fatalf("%+v", got)
	}
	s := snap(t, "claude", "draft", "working")
	s.Status = got
	expect(t, "draft", Decide(s, 100), Wait, "draft")
	expect(t, "changed owner", Decide(s, 101), Refuse, "owner_changed")
	for _, tc := range []struct{ msg, state, app, kind, want string }{
		{"2 shells still running", "working", "claude-code", "", "done"},
		{"10 shells still running", "working", "claude-code", "", "done"},
		{"Running 1 shell command", "working", "claude-code", "", "working"},
		{"1 shell still running", "blocked", "claude-code", "", "blocked"},
		{"1 shell still running", "working", "claude-code", "permission", "working"},
		{"1 shell still running", "working", "codex", "", "working"},
		{"Check 1 shell still running", "working", "claude-code", "", "working"},
		{"", "working", "claude-code", "", "working"},
	} {
		r := reports[1]
		r.Message, r.State, r.EffectiveApp, r.Kind = tc.msg, tc.state, tc.app, tc.kind
		if got := rootStatus([]programReport{r}); got.State != tc.want {
			t.Errorf("%+v got %s", tc, got.State)
		}
	}
}
