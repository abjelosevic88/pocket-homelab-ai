package server

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// Participants added to a finished council go through the steps they missed,
// the others are not asked again, and the verdict is written once more with
// everyone in it; the earlier verdict stays as a step. Another summary writer
// can take over the same way.
func TestPanelJoinRewritesTheVerdict(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, _ := person(t, s, h, "join@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	var started struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "council", "question": "Should we rewrite it?", "depth": "standard", "cwd": root,
		"seats": []map[string]any{{"provider": "claude", "model": "default", "role": "Sceptic"}, {"provider": "claude", "model": "default", "role": "Pragmatist"}},
		"chair": map[string]any{"provider": "claude", "model": "default"}}, 201, &started)
	p := panelDone(t, s, started.ID)
	if p.Status != "done" {
		t.Fatalf("panel %+v", p)
	}
	ctx := context.Background()
	before, _ := s.store.PanelSeats(ctx, p.ID)

	c.want("POST", "/api/v1/panels/"+p.ID+"/join", map[string]any{"seats": []map[string]any{{"provider": "claude", "model": "default", "role": "Optimist"}}}, 200, nil)
	p = panelDone(t, s, p.ID)
	if p.Status != "done" || len(p.Spec.Stages) != 4 || p.Stage != 4 {
		t.Fatalf("after join %+v %v", p, p.Error)
	}
	if p.Spec.Stages[2].Name != "The verdict · A, B" || p.Spec.Stages[3].Name != "The verdict" {
		t.Fatalf("steps %q %q", p.Spec.Stages[2].Name, p.Spec.Stages[3].Name)
	}
	if !strings.Contains(p.Result, "Claude, Optimist (C) agree") || !strings.Contains(p.Result, "saw-C") {
		t.Fatalf("result %q", p.Result)
	}
	seats, _ := s.store.PanelSeats(ctx, p.ID)
	var newcomer *store.PanelSeat
	for _, st := range seats {
		if st.Label == "C" {
			newcomer = st
		}
	}
	if newcomer == nil || newcomer.State != "done" {
		t.Fatalf("seats %+v", seats)
	}
	answers, _ := s.store.PanelAnswers(ctx, p.ID)
	per := map[int64]int{}
	for _, a := range answers {
		per[a.SeatID]++
	}
	if per[newcomer.ID] != 2 || per[before[0].ID] != 2 || per[before[1].ID] != 2 || per[before[2].ID] != 2 {
		t.Fatalf("answers per seat %v", per)
	}
	// the old participants were not asked again; the newcomer's critique saw A and B
	countUser := func(tid string) (n int, last string) {
		items, _ := s.store.ListItems(ctx, tid)
		for _, it := range items {
			if it.Kind == "user" {
				n++
				last = it.Body
			}
		}
		return
	}
	if n, _ := countUser(before[0].ThreadID); n != 2 {
		t.Fatalf("A was asked %d times", n)
	}
	if _, last := countUser(newcomer.ThreadID); !strings.Contains(last, "## Participant A (Sceptic)") || !strings.Contains(last, "## Participant B (Pragmatist)") {
		t.Fatalf("newcomer's critique %q", last)
	}

	// another summary writer: the one before keeps its verdicts and writes no more
	c.want("POST", "/api/v1/panels/"+p.ID+"/join", map[string]any{"chair": map[string]any{"provider": "claude", "model": "default", "effort": "low"}}, 200, nil)
	p = panelDone(t, s, p.ID)
	if p.Status != "done" || len(p.Spec.Stages) != 5 || !strings.Contains(p.Result, "saw-C") {
		t.Fatalf("after new chair %+v", p)
	}
	seats, _ = s.store.PanelSeats(ctx, p.ID)
	chairs := []*store.PanelSeat{}
	for _, st := range seats {
		if st.Chair {
			chairs = append(chairs, st)
		}
	}
	if len(chairs) != 2 || chairs[0].State != "replaced" || chairs[1].State != "done" || chairs[1].Effort != "low" {
		t.Fatalf("chairs %+v %+v", chairs[0], chairs[len(chairs)-1])
	}
	// run again takes the new one
	if in := s.panelAgainStart(ctx, p); in.Chair == nil || in.Chair.Effort != "low" || len(in.Seats) != 3 {
		t.Fatalf("again %+v", in)
	}
	// too many: A to H at most
	many := []map[string]any{}
	for i := 0; i < 6; i++ {
		many = append(many, map[string]any{"provider": "claude", "model": "default"})
	}
	c.want("POST", "/api/v1/panels/"+p.ID+"/join", map[string]any{"seats": many}, 400, nil)
}

// In a Refine panel the newcomers judge the current version in another round.
func TestPanelJoinRefineRunsARound(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, _ := person(t, s, h, "joinrefine@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	var started struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "refine", "material": "The plan: do it.", "depth": "quick", "cwd": root,
		"seats": []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default", "role": "Sceptic"}},
		"chair": map[string]any{"provider": "claude", "model": "default"}}, 201, &started)
	p := panelDone(t, s, started.ID)
	if p.Status != "done" || len(p.Spec.Stages) != 2 {
		t.Fatalf("panel %+v", p)
	}
	c.want("POST", "/api/v1/panels/"+p.ID+"/join", map[string]any{"seats": []map[string]any{{"provider": "claude", "model": "default", "role": "Optimist"}}}, 200, nil)
	p = panelDone(t, s, p.ID)
	if p.Status != "done" || len(p.Spec.Stages) != 4 {
		t.Fatalf("after join %+v %s", p.Spec.Stages, p.Error)
	}
	ctx := context.Background()
	seats, _ := s.store.PanelSeats(ctx, p.ID)
	answers, _ := s.store.PanelAnswers(ctx, p.ID)
	got := 0
	for _, a := range answers {
		for _, st := range seats {
			if st.ID == a.SeatID && st.Label == "C" && a.Stage == 2 {
				got++
			}
		}
	}
	if got != 1 {
		t.Fatalf("the newcomer did not judge the version: %d", got)
	}
}
