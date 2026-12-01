package server

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// A panel another app prepared: the sheet reads it, starting it keeps its id
// and its app, and the draft goes.
func TestPanelFromAnAppsDraft(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, u := person(t, s, h, "draft@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	d := &store.PanelDraft{ID: "11111111-2222-3333-4444-555555555555", UserID: u.ID, App: "projects", Kind: "council", Title: "Council: WEB-1 Faster sync",
		Question: "Judge WEB-1", Material: "## WEB-1: Faster sync", Cwd: root}
	if err := s.store.SavePanelDraft(ctx, d); err != nil {
		t.Fatal(err)
	}
	var got store.PanelDraft
	c.want("GET", "/api/v1/panels/drafts/"+d.ID, nil, 200, &got)
	if got.Kind != "council" || got.Question != "Judge WEB-1" || got.Material != "## WEB-1: Faster sync" || got.Cwd != root || got.App != "projects" {
		t.Fatalf("draft: %+v", got)
	}
	seats := []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}}
	var started struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	// the person changed the question and picked the participants
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "ask", "question": "Judge WEB-1, briefly", "material": got.Material, "depth": "quick", "seats": seats, "draft_id": d.ID}, 201, &started)
	if started.ID != d.ID || started.Title != "Council: WEB-1 Faster sync" {
		t.Fatalf("started: %+v", started)
	}
	p := panelDone(t, s, started.ID)
	if p.Spec.App != "projects" || p.Question != "Judge WEB-1, briefly" {
		t.Fatalf("panel: app %q question %q", p.Spec.App, p.Question)
	}
	if _, err := s.store.GetPanelDraft(ctx, u.ID, d.ID); err == nil {
		t.Fatal("draft kept after starting")
	}
	// starting it twice: gone
	if code, body := c.call("POST", "/api/v1/panels", map[string]any{"kind": "ask", "question": "q", "seats": seats, "draft_id": d.ID}); code != 400 || !strings.Contains(string(body), "gone") {
		t.Fatalf("second start: %d %s", code, body)
	}
}
