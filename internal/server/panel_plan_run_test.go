package server

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

func TestPlanCheckVerdict(t *testing.T) {
	for text, want := range map[string]string{"ok\nCHECK: pass": "pass", "**CHECK: fail — tests red**": "fail", "CHECK: pass\nlater\nCHECK: fail - x": "fail", "nothing": ""} {
		if got, _ := planCheckVerdict(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
	if _, note := planCheckVerdict("CHECK: fail — tests red"); note != "tests red" {
		t.Fatalf("note %q", note)
	}
}

// A plan runs by itself: phase 1 starts, its done report is checked by a
// check conversation and taken, phase 2 starts; a stuck phase pauses the run;
// resumed, it goes on, and with every phase done the run ends.
func TestPlanRuns(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, u := person(t, s, h, "planrun@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var v struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "refine", "material": "Phase 1 build, phase 2 ship.", "depth": "quick", "cwd": root,
		"seats": []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}},
		"chair": map[string]any{"provider": "claude", "model": "default"}}, 201, &v)
	id := v.ID
	panelDone(t, s, id)
	// not before the phases are read
	c.want("PUT", "/api/v1/panels/"+id+"/phases/run", map[string]any{"on": true}, 400, nil)
	c.want("POST", "/api/v1/panels/"+id+"/phases/read", nil, 200, nil)
	phases := func() []*store.PanelPhase {
		l, _ := s.store.PanelPhases(ctx, id)
		return l
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				p, _ := s.store.GetPanelAny(ctx, id)
				t.Fatalf("%s never happened: run %+v", what, p.Spec.Run)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	wait("reading the phases", func() bool { return len(phases()) == 2 })
	build, ship := phases()[0], phases()[1]
	if len(ship.BlockedBy) != 1 || ship.BlockedBy[0] != build.ID || len(build.BlockedBy) != 0 { // Ship waits for Build
		t.Fatalf("blocked by %v / %v", build.BlockedBy, ship.BlockedBy)
	}

	// filed as Pocket Projects issues by a conversation, linked back phase by phase
	var th struct {
		ID string `json:"id"`
	}
	c.want("POST", "/api/v1/panels/"+id+"/phases/file", map[string]any{"team": "WEB"}, 201, &th)
	its, _ := s.store.ListItems(ctx, th.ID)
	for _, want := range []string{"pocket_projects_create_issue in team WEB", "Blocked by: phase 1", "pocket_projects_relate", "blocked_by", "pocket_panel_phase_issue", "phase_id " + itoa(ship.ID), "- [ ] Push c"} {
		if len(its) == 0 || !strings.Contains(its[0].Body, want) {
			t.Fatalf("the filing brief lacks %q: %+v", want, its)
		}
	}
	_, _, _, filer := agentParent(t, s, u, root, "default")
	filer.call("pocket_panel_phase_issue", map[string]any{"phase_id": build.ID, "ref": "web-12", "url": "https://projects.example.test/issue/WEB-12"})
	if ph := phases()[0]; ph.Issue == nil || ph.Issue.Ref != "WEB-12" {
		t.Fatalf("issue %+v", ph.Issue)
	}
	c.want("POST", "/api/v1/panels/"+id+"/phases/file", map[string]any{"team": "WEB"}, 201, &th)
	if its, _ = s.store.ListItems(ctx, th.ID); !strings.Contains(its[0].Body, "already filed as WEB-12") {
		t.Fatalf("filed again: %s", its[0].Body)
	}
	c.want("PUT", "/api/v1/panels/"+id+"/phases/run", map[string]any{"on": true, "check": true, "access": "auto"}, 200, nil)
	wait("phase 1 starting", func() bool { ph := phases()[0]; return ph.Run != nil && ph.Run.ThreadID != "" })
	first := phases()[0].Run.ThreadID
	items, _ := s.store.ListItems(ctx, first)
	if len(items) == 0 || !strings.Contains(items[0].Body, "runs by itself") || !strings.Contains(items[0].Body, "phase_id "+itoa(build.ID)) {
		t.Fatalf("phase 1 brief: %+v", items)
	}
	if ph := phases()[1]; ph.Run != nil {
		t.Fatal("phase 2 started before phase 1 was done")
	}
	_, _, _, tools := agentParent(t, s, u, root, "default")
	tools.call("pocket_panel_phase_report", map[string]any{"phase_id": build.ID, "state": "done", "summary": "Built a and b.", "steps_done": []string{"Write a", "Write b"}})
	// checked, taken, and phase 2 started
	wait("phase 1 checked and done", func() bool {
		ph := phases()[0]
		return ph.Status == "done" && ph.Check != nil && ph.Check.State == "pass"
	})
	wait("phase 2 starting", func() bool { ph := phases()[1]; return ph.Run != nil && ph.Run.ThreadID != "" })
	if ph := phases()[0]; !ph.Steps[0].Done || !ph.Steps[1].Done {
		t.Fatalf("steps not ticked: %+v", ph.Steps)
	}
	// stuck: the run pauses
	tools.call("pocket_panel_phase_report", map[string]any{"phase_id": ship.ID, "state": "blocked", "summary": "No access to the registry."})
	wait("the pause", func() bool { p, _ := s.store.GetPanelAny(ctx, id); return p.Spec.Run.Paused != "" })
	if p, _ := s.store.GetPanelAny(ctx, id); !strings.Contains(p.Spec.Run.Paused, "is stuck: No access") || !p.Spec.Run.On {
		t.Fatalf("pause %+v", p.Spec.Run)
	}
	// the person drops the report and resumes; the agent reports done, the check passes, the plan is done
	c.want("POST", "/api/v1/panels/"+id+"/phases/"+itoa(ship.ID)+"/report", map[string]any{"take": false}, 200, nil)
	c.want("PUT", "/api/v1/panels/"+id+"/phases/run", map[string]any{"on": true, "check": true, "access": "auto"}, 200, nil)
	tools.call("pocket_panel_phase_report", map[string]any{"phase_id": ship.ID, "state": "done", "summary": "Pushed c."})
	wait("the end of the run", func() bool { p, _ := s.store.GetPanelAny(ctx, id); return !p.Spec.Run.On && p.Spec.Run.Finished != "" })
	if ph := phases()[1]; ph.Status != "done" {
		t.Fatalf("phase 2 %+v", ph)
	}
}
