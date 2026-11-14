package claude

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/vizkid/roar/internal/envelope"
	"github.com/vizkid/roar/internal/store"
)

func TestTranscriptLocatorFollowsSessionNotCwd(t *testing.T) {
	cfg := t.TempDir()
	os.MkdirAll(filepath.Join(cfg, "sessions"), 0700)
	metadata := filepath.Join(cfg, "sessions", "42.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(metadata, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	original := filepath.Join(cfg, "projects", "-original", "session-one.jsonl")
	os.MkdirAll(filepath.Dir(original), 0700)
	os.WriteFile(original, nil, 0600)
	write(`{"sessionId":"session-one","cwd":"/original"}`)
	locate := TranscriptLocator(cfg, 42)
	if p, err := locate(); err != nil || p != original {
		t.Fatalf("initial %s %v", p, err)
	}
	write(`{"sessionId":"session-one","cwd":"/worktrees/new"}`)
	if p, err := locate(); err != nil || p != original {
		t.Fatalf("cwd change %s %v", p, err)
	}
	if p, err := TranscriptPath(cfg, 42); err != nil || p != original {
		t.Fatalf("adapter restart %s %v", p, err)
	}
	next := filepath.Join(cfg, "projects", "-original", "session-two.jsonl")
	os.WriteFile(next, nil, 0600)
	write(`{"sessionId":"session-two","cwd":"/worktrees/new"}`)
	if p, err := locate(); err != nil || p != next {
		t.Fatalf("clear %s %v", p, err)
	}
	duplicate := filepath.Join(cfg, "projects", "-duplicate", "session-two.jsonl")
	os.MkdirAll(filepath.Dir(duplicate), 0700)
	os.WriteFile(duplicate, nil, 0600)
	if _, err := TranscriptPath(cfg, 42); err == nil {
		t.Fatal("ambiguous transcript accepted")
	}
}

func TestReceiptAfterCwdChangeReleasesCapacity(t *testing.T) {
	st := newStore(t)
	st.Limits.Messages = 1
	id := put(t, st, envelope.Inform)
	now := time.Now().Add(-time.Second)
	c, err := st.Claim(id)
	if err != nil {
		t.Fatal(err)
	}
	err = c.Move(store.Written, now, func(r *store.Record) { r.Writer = "mcp:old"; r.WrittenAt = now })
	c.Release()
	if err != nil {
		t.Fatal(err)
	}
	cfg := t.TempDir()
	os.MkdirAll(filepath.Join(cfg, "sessions"), 0700)
	os.WriteFile(filepath.Join(cfg, "sessions", "42.json"), []byte(`{"sessionId":"s","cwd":"/changed"}`), 0600)
	path := filepath.Join(cfg, "projects", "-original", "s.jsonl")
	os.MkdirAll(filepath.Dir(path), 0700)
	receipt := line(t, map[string]any{"type": "user", "isMeta": true, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "sessionId": "s", "origin": map[string]string{"kind": "channel", "server": "roar"}, "message": map[string]any{"content": envelopeText(id)}})
	os.WriteFile(path, append(receipt, '\n'), 0600)
	d := newDeliverer(Config{Store: st, Block: block, Transcript: TranscriptLocator(cfg, 42), Now: time.Now, Log: io.Discard}, nil)
	d.scan(true)
	m, err := st.Get(id)
	if err != nil || m.Record.State != store.Read || m.Record.Proof != "claude_transcript" {
		t.Fatalf("receipt %+v %v", m.Record, err)
	}
	put(t, st, envelope.Inform)
}
