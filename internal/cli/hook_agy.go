package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/vizkid/roar/internal/agy"
	"github.com/vizkid/roar/internal/store"
)

type agyHookInput struct {
	HookEventName  string `json:"hookEventName"`
	ConversationID string `json:"conversationId"`
	TranscriptPath string `json:"transcriptPath"`
	LastUserInput  string `json:"lastUserInput"`
}

type agyHookOutput struct {
	Decision            string          `json:"decision,omitempty"`
	InjectSteps         []agyInjectStep `json:"injectSteps,omitempty"`
	TerminationBehavior string          `json:"terminationBehavior,omitempty"`
}

type agyInjectStep struct {
	UserMessage   string            `json:"userMessage,omitempty"`
	SystemMessage *agySystemMessage `json:"systemMessage,omitempty"`
}

type agySystemMessage struct {
	SystemMessage string `json:"systemMessage"`
}

const agyBindReminder = "This Antigravity session runs in a Rex pane and is not yet bound to Roar. Before answering, run `roar bind agy` with `BypassSandbox: true` once so other panes can message you."

// cmdHookAgy runs as Antigravity's SessionStart, PreInvocation, PostInvocation,
// and Stop hook. It always prints valid JSON and exits 0 so it never blocks agy.
func cmdHookAgy(ctx context.Context, env Env) error {
	var in agyHookInput
	if err := json.NewDecoder(io.LimitReader(env.Stdin, 1<<20)).Decode(&in); err != nil {
		return writeHookJSON(env, agyHookOutput{})
	}
	out := handleHookAgy(ctx, env, in)
	return writeHookJSON(env, out)
}

func noopHookOutput(event string) agyHookOutput {
	if event == "Stop" {
		return agyHookOutput{Decision: "allow"}
	}
	return agyHookOutput{}
}

func writeHookJSON(env Env, out agyHookOutput) error {
	b, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintln(env.Stdout, "{}")
		return nil
	}
	fmt.Fprintln(env.Stdout, string(b))
	return nil
}

func handleHookAgy(ctx context.Context, env Env, in agyHookInput) agyHookOutput {
	noop := noopHookOutput(in.HookEventName)
	session, block := env.Getenv("REX_SESSION"), env.Getenv("REX_BLOCK")
	if session == "" || block == "" || in.ConversationID == "" {
		return noop
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rc := localRex(env)
	p, err := rc.Process(ctx, session, block)
	if err != nil || p.LastExit != nil || p.Foreground == nil || p.Foreground.Agent() != "agy" || !ownPane(ctx, rc, session, block) {
		return noop
	}
	st, err := openStore(env)
	if err != nil {
		return noop
	}
	pid := p.Foreground.PID
	b, bound := st.AgyBinding(block)
	if !bound || b.PID != pid {
		if in.HookEventName == "SessionStart" && !isBindPrompt(in.LastUserInput) && st.MarkAgyPrompted(block, pid) {
			return agyHookOutput{
				InjectSteps: []agyInjectStep{{SystemMessage: &agySystemMessage{SystemMessage: agyBindReminder}}},
			}
		}
		return noop
	}
	if in.ConversationID != b.Conversation {
		info, err := agy.GetConversation(ctx, b.Address, b.Token, in.ConversationID)
		if err != nil {
			if errors.Is(err, agy.ErrUnauthenticated) {
				st.UnbindAgy(block)
			}
			return noop
		}
		if info.ParentID != "" {
			// Subagents never update the pane's binding or steal pane messages.
			return noop
		}
		b.Conversation, b.At = in.ConversationID, env.Now()
		if err := st.BindAgy(block, b); err != nil {
			return noop
		}
	}
	writer := fmt.Sprintf("agy-hook:%d:%s", pid, in.ConversationID)
	reconcileAgyHook(st, block, writer, in.TranscriptPath, in.HookEventName == "Stop", env.Now)
	if in.HookEventName == "Stop" {
		st.WakeBlock(block)
		return noop
	}
	if in.HookEventName != "PreInvocation" && in.HookEventName != "PostInvocation" {
		return noop
	}
	rendered, ok := claimNextAgyHook(st, block, writer, env.Now)
	if !ok {
		return noop
	}
	out := agyHookOutput{InjectSteps: []agyInjectStep{{UserMessage: rendered}}}
	if in.HookEventName == "PostInvocation" {
		out.TerminationBehavior = "force_continue"
	}
	return out
}

func isBindPrompt(prompt string) bool {
	s := strings.TrimSpace(prompt)
	return s == "/roar-bind" || strings.HasPrefix(s, "/roar-bind ") ||
		s == "/roar:roar-bind" || strings.HasPrefix(s, "/roar:roar-bind ")
}

// reconcileAgyHook confirms written hook deliveries against transcriptPath.
// On Stop, any unconfirmed write absent from a readable transcript returns to queued.
func reconcileAgyHook(st *store.Store, block, writer, transcript string, onStop bool, now func() time.Time) {
	msgs, err := st.Unfinished(block)
	if err != nil {
		return
	}
	var pending []store.Message
	for _, m := range msgs {
		if m.Record.State == store.Written && m.Record.Writer == writer {
			pending = append(pending, m)
		}
	}
	if len(pending) == 0 || transcript == "" {
		return
	}
	seen, readable := agyTranscriptReceipts(transcript, pending)
	if !readable {
		return
	}
	for _, m := range pending {
		c, err := st.Claim(m.Envelope.ID)
		if err != nil {
			continue
		}
		if c.Message().Record.State == store.Written && c.Message().Record.Writer == writer {
			if seen[m.Envelope.ID] {
				_ = c.Move(store.Read, now(), func(r *store.Record) {
					r.Proof, r.Boundary = "agy_hook", "mid_turn"
				})
			} else if onStop {
				_ = c.Move(store.Queued, now(), func(r *store.Record) {
					r.Writer, r.HoldReason = "", ""
				})
			}
		}
		c.Release()
	}
}

func claimNextAgyHook(st *store.Store, block, writer string, now func() time.Time) (string, bool) {
	pane, err := st.LockPane(block)
	if err != nil {
		return "", false
	}
	defer pane.Release()
	msgs, err := st.Unfinished(block)
	if err != nil {
		return "", false
	}
	var next *store.Message
	for i := range msgs {
		r := msgs[i].Record
		if r.State == store.Written && r.Writer == writer {
			// Wait for the previous hook injection to appear in the transcript.
			return "", false
		}
		if r.State == store.Queued && next == nil {
			next = &msgs[i]
		}
	}
	if next == nil {
		return "", false
	}
	c, err := st.Claim(next.Envelope.ID)
	if err != nil {
		return "", false
	}
	defer c.Release()
	if c.Message().Record.State != store.Queued {
		return "", false
	}
	t := now()
	if err := c.Move(store.Written, t, func(r *store.Record) {
		r.Writer, r.WrittenAt = writer, t
	}); err != nil {
		return "", false
	}
	return c.Message().Render(), true
}

// agyTranscriptReceipts scans transcript_full.jsonl for USER_INPUT records
// containing a Roar header line for any of pending.
func agyTranscriptReceipts(path string, pending []store.Message) (map[string]bool, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	want := make(map[string]string, len(pending))
	for _, m := range pending {
		want[m.Envelope.ID] = "[roar " + m.Envelope.ID + " "
	}
	found := map[string]bool{}
	rd := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := rd.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, []byte("[roar ")) {
			var rec struct {
				Type    string `json:"type"`
				Content string `json:"content"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "USER_INPUT" {
				for id, prefix := range want {
					if !found[id] && hasHeaderLine(rec.Content, prefix) {
						found[id] = true
					}
				}
			}
		}
		if err != nil {
			return found, errors.Is(err, io.EOF)
		}
	}
}

func hasHeaderLine(content, prefix string) bool {
	for line := range strings.SplitSeq(content, "\n") {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}
