package agy

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vizkid/roar/internal/store"
)

func TestGetConversationAndReachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != getConversationPath {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Connect-Protocol-Version") != "1" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("x-antigravity-csrf-token") != "T1" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"code":"unauthenticated","message":"missing csrf"}`))
			return
		}
		var req struct {
			ConversationID string `json:"conversationId"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		switch req.ConversationID {
		case "root-1":
			w.Write([]byte(`{"metadata":{"rootConversationId":"root-1"},"state":{"runState":"RUN_STATE_IDLE"}}`))
		case "sub-1":
			w.Write([]byte(`{"metadata":{"parentConversationId":"root-1","rootConversationId":"root-1"},"state":{"runState":"RUN_STATE_RUNNING"}}`))
		case "gone":
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"code":"not_found","message":"conversation not found"}`))
		default:
			w.WriteHeader(http.StatusPreconditionFailed)
			w.Write([]byte(`{"code":"failed_precondition","message":"cancelling"}`))
		}
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	c, err := GetConversation(t.Context(), addr, "T1", "root-1")
	if err != nil || c.ID != "root-1" || c.ParentID != "" || c.RootID != "root-1" || c.RunState != "RUN_STATE_IDLE" {
		t.Fatalf("root: %+v, %v", c, err)
	}
	sub, err := GetConversation(t.Context(), addr, "T1", "sub-1")
	if err != nil || sub.ParentID != "root-1" || sub.RootID != "root-1" || sub.RunState != "RUN_STATE_RUNNING" {
		t.Fatalf("sub: %+v, %v", sub, err)
	}
	if _, err := GetConversation(t.Context(), addr, "bad", "root-1"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("bad token: %v", err)
	}
	if _, err := GetConversation(t.Context(), addr, "T1", "gone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("gone: %v", err)
	}
	if _, err := GetConversation(t.Context(), addr, "T1", "other"); !errors.Is(err, ErrRejected) {
		t.Fatalf("other: %v", err)
	}

	ok, note := Reachable(t.Context(), store.AgyBinding{Address: addr, Token: "T1", Conversation: "root-1"})
	if !ok || note != "" {
		t.Fatalf("reachable root: %v %q", ok, note)
	}
	ok, note = Reachable(t.Context(), store.AgyBinding{Address: addr, Token: "bad", Conversation: "root-1"})
	if ok || note != "agy_token_stale" {
		t.Fatalf("bad token: %v %q", ok, note)
	}
	ok, note = Reachable(t.Context(), store.AgyBinding{Address: addr, Token: "T1", Conversation: "gone"})
	if ok || note != "agy_conversation_missing" {
		t.Fatalf("gone: %v %q", ok, note)
	}
	srv.Close()
	ok, note = Reachable(t.Context(), store.AgyBinding{Address: addr, Token: "T1", Conversation: "root-1"})
	if ok || note != "agy_api_unreachable" {
		t.Fatalf("closed: %v %q", ok, note)
	}
}
