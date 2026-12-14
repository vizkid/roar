package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vizkid/roar/internal/store"
)

// APITimeout bounds one local ConversationService/GetConversation call.
var APITimeout = 2 * time.Second

// Sentinel errors classifying local agent API failures.
var (
	ErrUnauthenticated = errors.New("agy unauthenticated")
	ErrNotFound        = errors.New("agy conversation not found")
	ErrUnreachable     = errors.New("agy api unreachable")
	ErrRejected        = errors.New("agy api rejected")
)

// Conversation is the subset of GetConversation Roar uses to filter
// subagents and gate idle delivery.
type Conversation struct {
	ID       string
	ParentID string
	RootID   string
	RunState string
}

const getConversationPath = "/product.v1.ConversationService/GetConversation"

// GetConversation queries agy's local HTTP ConnectRPC API for conversation
// metadata and run state.
func GetConversation(ctx context.Context, addr, token, conv string) (Conversation, error) {
	if addr == "" || token == "" || conv == "" {
		return Conversation{}, fmt.Errorf("%w: missing credentials", ErrUnreachable)
	}
	base := addr
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	body, err := json.Marshal(map[string]string{"conversationId": conv})
	if err != nil {
		return Conversation{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, APITimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+getConversationPath, bytes.NewReader(body))
	if err != nil {
		return Conversation{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Connect-Protocol-Version", "1")
	req.Header.Set("x-antigravity-csrf-token", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return Conversation{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Conversation{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	if resp.StatusCode != http.StatusOK {
		return Conversation{}, classifyHTTP(resp.StatusCode, raw)
	}
	var wire struct {
		Metadata struct {
			ConversationID       string `json:"conversationId"`
			ParentConversationID string `json:"parentConversationId"`
			RootConversationID   string `json:"rootConversationId"`
		} `json:"metadata"`
		State struct {
			RunState string `json:"runState"`
		} `json:"state"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Conversation{}, fmt.Errorf("%w: unreadable response", ErrRejected)
	}
	id := wire.Metadata.ConversationID
	if id == "" {
		id = conv
	}
	return Conversation{
		ID:       id,
		ParentID: wire.Metadata.ParentConversationID,
		RootID:   wire.Metadata.RootConversationID,
		RunState: wire.State.RunState,
	}, nil
}

// Reachable reports whether a bound agy pane's local API accepts the binding.
// The note matches roar panes conventions when unreachable or invalid.
func Reachable(ctx context.Context, b store.AgyBinding) (bool, string) {
	_, err := GetConversation(ctx, b.Address, b.Token, b.Conversation)
	switch {
	case err == nil:
		return true, ""
	case errors.Is(err, ErrUnauthenticated):
		return false, "agy_token_stale"
	case errors.Is(err, ErrNotFound):
		return false, "agy_conversation_missing"
	case errors.Is(err, ErrUnreachable):
		return false, "agy_api_unreachable"
	default:
		return false, "agy_api_error"
	}
}

func classifyHTTP(status int, raw []byte) error {
	var rpcErr struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &rpcErr)
	msg := strings.TrimSpace(rpcErr.Message)
	if msg == "" {
		msg = strings.TrimSpace(string(raw))
	}
	code := strings.ToLower(rpcErr.Code)
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden || code == "unauthenticated" || code == "permission_denied":
		return fmt.Errorf("%w: %s", ErrUnauthenticated, msg)
	case status == http.StatusNotFound || code == "not_found":
		return fmt.Errorf("%w: %s", ErrNotFound, msg)
	default:
		return fmt.Errorf("%w: HTTP %d: %s", ErrRejected, status, msg)
	}
}

func isAuthError(msg string) bool {
	s := strings.ToLower(msg)
	return strings.Contains(s, "unauthenticated") || strings.Contains(s, "csrf token") || strings.Contains(s, "permissiondenied") || strings.Contains(s, "permission_denied")
}

func isNotFoundError(msg string) bool {
	s := strings.ToLower(msg)
	return strings.Contains(s, "notfound") || strings.Contains(s, "not_found") || strings.Contains(s, "conversation not found")
}
