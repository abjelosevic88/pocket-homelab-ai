package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
)

// The Ask panel offers every engine that is installed and signed in, and a
// chat with none picked gets the person's default for apps.
func TestAskOtherEngines(t *testing.T) {
	s, h, _ := testServer(t)
	c, u := person(t, s, h, "ask-engines@example.test", "admin", true)
	s.provMu.Lock()
	s.provList = []agent.Provider{
		{ID: "claude", Name: "Claude Code", Available: true},
		{ID: "codex", Name: "Codex", Available: true, Models: []agent.Model{{ID: "gpt-5.5", Name: "GPT-5.5"}}},
		{ID: "antigravity", Name: "Antigravity CLI", Available: true, Models: []agent.Model{{ID: "gemini-4-neon", Name: "Gemini 4 Neon"}}},
		{ID: "gemini", Name: "Gemini CLI", Available: false, Models: []agent.Model{{ID: "gemini-3-pro", Name: "Gemini 3 Pro"}}},
	}
	s.provAt = time.Now()
	s.provBins = s.cliTargets()
	s.provMu.Unlock()

	var out struct {
		Models []askModelOption          `json:"models"`
		Def    struct{ ID, Name string } `json:"default"`
	}
	code, body := c.do("GET", "/api/v1/ask/models", "", nil)
	if json.Unmarshal(body, &out) != nil || code != 200 || len(out.Models) != 4 || out.Models[3].ID != "codex/gpt-5.5" || out.Models[3].Engine != "Codex" || out.Def.ID != "sonnet" || out.Def.Name != "Sonnet" {
		t.Fatalf("models: %d %s", code, body)
	}

	ctx := context.Background()
	st, _ := s.store.GetSettings(ctx, u.ID)
	for id, want := range map[string][2]string{
		"":              {"claude", "sonnet"},
		"opus":          {"claude", "opus"},
		"codex/gpt-5.5": {"codex", "gpt-5.5"},
		"codex/default": {"codex", ""},
	} {
		p, m, err := s.askEngine(ctx, u, st, id)
		if err != nil || p != want[0] || m != want[1] {
			t.Errorf("%q → %s %s %v, want %v", id, p, m, err, want)
		}
	}
	for _, bad := range []string{"gemini/gemini-3-pro", "antigravity/gemini-4-neon", "nope/x", "sonnet; rm", "claude/"} {
		if _, _, err := s.askEngine(ctx, u, st, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// the default for apps is the default here too; a stale Antigravity default falls back to Sonnet
	st.AppModel = "antigravity/gemini-4-neon"
	if p, m, err := s.askEngine(ctx, u, st, ""); err != nil || p != "claude" || m != "sonnet" {
		t.Fatalf("antigravity fallback: %s %s %v", p, m, err)
	}
	st.AppModel = "codex/gpt-5.5"
	if p, m, err := s.askEngine(ctx, u, st, ""); err != nil || p != "codex" || m != "gpt-5.5" {
		t.Fatalf("default: %s %s %v", p, m, err)
	}
	if askMode("codex") != "read-only" || askMode("claude") != "default" || askMode("antigravity") == "full-access" {
		t.Fatal("ask modes")
	}
	if !askModelOK("claude", "opus") || askModelOK("claude", "codex/gpt-5.5") || !askModelOK("codex", "gpt-5.4") || askModelOK("codex", "codex/gpt-5.4") {
		t.Fatal("model switches")
	}
}
