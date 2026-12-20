package server

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// More than one account keeps accounts apart; it is not a way past a plan's
// limit. A Codex conversation whose login is at its limit stays there.
func TestCodexConversationStaysOnAFullAccount(t *testing.T) {
	s, h, root := testServer(t)
	owner, u := person(t, s, h, "limits@example.test", "admin", true)
	ctx := t.Context()
	other := &store.Account{Provider: "codex", Label: "Second", Home: t.TempDir(), UserID: &u.ID}
	if err := s.store.CreateAccount(ctx, other); err != nil {
		t.Fatal(err)
	}
	move := map[string]any{"account_id": other.ID}
	soon := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)

	started := &store.Thread{ID: uuid.NewString(), UserID: u.ID, Provider: "codex", Mode: "on-request", Cwd: root, Title: "Fix the build", ProviderSessionID: "codex-session-1"}
	if err := s.store.CreateThread(ctx, started); err != nil {
		t.Fatal(err)
	}

	// at its limit: the move is refused and says why
	s.rt.setLimits("codex", []agent.Window{{ID: "primary", Name: "5 hours", Used: 1, ResetsAt: soon}, {ID: "secondary", Name: "7 days", Used: 0.4, ResetsAt: soon}}, nil, true, "")
	code, body := owner.do("PATCH", "/api/v1/threads/"+started.ID, "application/json", []byte(`{"account_id":`+itoa(other.ID)+`}`))
	if code != 409 || !strings.Contains(string(body), "reached its limit (5 hours)") || !strings.Contains(string(body), "OpenAI") {
		t.Fatalf("moved a conversation off a full account: %d %s", code, body)
	}
	if got, _ := s.store.GetThread(ctx, u.ID, started.ID); got == nil || got.AccountID != 0 {
		t.Fatalf("the conversation changed account: %+v", got)
	}

	// a Claude conversation is not held (its terms do not address this)
	s.rt.setLimits("claude", []agent.Window{{ID: "five_hour", Name: "5 hours", Used: 1, ResetsAt: soon}}, nil, true, "")
	claudeOther := &store.Account{Provider: "claude", Label: "Second Claude", Home: t.TempDir(), UserID: &u.ID}
	if err := s.store.CreateAccount(ctx, claudeOther); err != nil {
		t.Fatal(err)
	}
	onClaude := thread(t, s, u.ID, root)
	owner.want("PATCH", "/api/v1/threads/"+onClaude.ID, map[string]any{"account_id": claudeOther.ID}, 200, nil)

	// a reading whose reset time has passed is old: the limit is gone
	s.rt.setLimits("codex", []agent.Window{{ID: "primary", Name: "5 hours", Used: 1, ResetsAt: past}}, nil, true, "")
	owner.want("PATCH", "/api/v1/threads/"+started.ID, move, 200, nil)
	// and with room left, accounts can be kept apart as before
	s.rt.setLimits(limitsKey("codex", other.ID), []agent.Window{{ID: "primary", Name: "5 hours", Used: 0.2, ResetsAt: soon}}, nil, true, "")
	owner.want("PATCH", "/api/v1/threads/"+started.ID, map[string]any{"account_id": 0}, 200, nil)
}
