package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// The fake Antigravity agent API. The agent, built as agy with
// TESTAGENT_API set to a directory, serves ConversationService/GetConversation
// and /send over loopback HTTP on an ephemeral port written to <dir>/addr.
// It accepts conversation C1 with token T1. Optional control files in <dir>:
//   - run_state: override state.runState returned by GetConversation
//   - reject:    return a transient FailedPrecondition error from /send
//   - garble:    deliver the message, then return non-JSON so the client exits 2

const apiConversation, apiToken = "C1", "T1"

// agentapi runs the client and exits.
func agentapi(args []string) {
	if len(args) != 3 || args[0] != "send-message" {
		fmt.Println("Usage: agentapi send-message [--title=<title>] <recipient_id> <content>")
		os.Exit(1)
	}
	addr := os.Getenv("ANTIGRAVITY_LS_ADDRESS")
	reply := func(v map[string]any) {
		json.NewEncoder(os.Stdout).Encode(v)
		os.Exit(0)
	}
	if addr == "" {
		reply(map[string]any{"error": "ANTIGRAVITY_LS_ADDRESS is not set"})
	}
	body, _ := json.Marshal(map[string]string{"conversation": args[1], "text": args[2]})
	req, err := http.NewRequest(http.MethodPost, "http://"+addr+"/send", bytes.NewReader(body))
	if err != nil {
		reply(map[string]any{"error": err.Error()})
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-antigravity-csrf-token", os.Getenv("ANTIGRAVITY_CSRF_TOKEN"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		reply(map[string]any{"error": err.Error()})
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	os.Stdout.Write(raw)
	if resp.StatusCode != http.StatusOK {
		os.Exit(2)
	}
	os.Exit(0)
}

// serveAPI serves GetConversation and /send over local HTTP.
func (a *agent) serveAPI(dir string) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/product.v1.ConversationService/GetConversation", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-antigravity-csrf-token") != apiToken {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"code":"unauthenticated","message":"missing CSRF token"}`))
			return
		}
		var req struct {
			ConversationID string `json:"conversationId"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if req.ConversationID != apiConversation {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"code":"not_found","message":"conversation not found"}`))
			return
		}
		runState := "RUN_STATE_IDLE"
		a.mu.Lock()
		if a.state == "working" {
			runState = "RUN_STATE_RUNNING"
		}
		a.mu.Unlock()
		if b, err := os.ReadFile(filepath.Join(dir, "run_state")); err == nil && strings.TrimSpace(string(b)) != "" {
			runState = strings.TrimSpace(string(b))
		}
		json.NewEncoder(w).Encode(map[string]any{
			"metadata": map[string]string{"conversationId": apiConversation, "rootConversationId": apiConversation},
			"state":    map[string]string{"runState": runState},
		})
	})
	mux.HandleFunc("/send", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Conversation string `json:"conversation"`
			Text         string `json:"text"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		switch {
		case r.Header.Get("x-antigravity-csrf-token") != apiToken:
			json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{}, "error": "rpc error: code = Unauthenticated desc = unauthenticated: missing CSRF token"})
			return
		case req.Conversation != apiConversation:
			json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{}, "error": "rpc error: code = NotFound desc = conversation not found"})
			return
		}
		if _, err := os.Stat(filepath.Join(dir, "reject")); err == nil {
			json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{}, "error": "rpc error: code = FailedPrecondition desc = conversation cancelling"})
			return
		}
		a.receive(req.Text)
		if _, err := os.Stat(filepath.Join(dir, "garble")); err == nil {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte("panic: runtime error\n"))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"sendMessage": map[string]string{"recipientId": req.Conversation, "content": req.Text}}})
	})
	tmp := filepath.Join(dir, ".addr")
	if os.WriteFile(tmp, []byte(ln.Addr().String()), 0o600) == nil {
		os.Rename(tmp, filepath.Join(dir, "addr"))
	}
	_ = http.Serve(ln, mux)
}
