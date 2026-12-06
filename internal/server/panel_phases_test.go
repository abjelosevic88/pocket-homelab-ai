package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// A plan's phases: read from the current version, started one by one as
// conversations, reported on by their agents, taken by the person, and read
// again from a new version without losing what was done.
func TestPlanPhases(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, u := person(t, s, h, "phases@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	type phase struct {
		ID       int64  `json:"id"`
		N        int    `json:"n"`
		Title    string `json:"title"`
		Goal     string `json:"goal"`
		DoneWhen string `json:"done_when"`
		Status   string `json:"status"`
		Gone     bool   `json:"gone"`
		Steps    []struct {
			Text  string `json:"text"`
			Done  bool   `json:"done"`
			Added bool   `json:"added"`
		} `json:"steps"`
		Report struct {
			State   string   `json:"state"`
			Summary string   `json:"summary"`
			Left    []string `json:"left"`
		} `json:"report"`
		Threads []struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"threads"`
	}
	type view struct {
		ID     string `json:"id"`
		Phases *struct {
			VersionN int     `json:"version_n"`
			State    string  `json:"state"`
			Error    string  `json:"error"`
			List     []phase `json:"list"`
		} `json:"phases"`
	}
	var v view
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "refine", "material": "Phase 1 build, phase 2 ship.", "depth": "quick", "cwd": root, "title": "Ship plan",
		"seats": []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}},
		"chair": map[string]any{"provider": "claude", "model": "default"}}, 201, &v)
	id := v.ID
	panelDone(t, s, id)
	get := func() view {
		var x view
		c.want("GET", "/api/v1/panels/"+id, nil, 200, &x)
		return x
	}
	if v = get(); v.Phases == nil || v.Phases.State != "" || len(v.Phases.List) != 0 {
		t.Fatalf("before reading: %+v", v.Phases)
	}
	ready := func() view {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			x := get()
			if x.Phases.State == "ready" || x.Phases.State == "failed" {
				if x.Phases.State == "failed" {
					t.Fatalf("reading failed: %s", x.Phases.Error)
				}
				return x
			}
			if time.Now().After(deadline) {
				t.Fatalf("the phases were never read: %+v", x.Phases)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	c.want("POST", "/api/v1/panels/"+id+"/phases/read", nil, 200, nil)
	v = ready()
	// read by Sonnet at medium effort unless the person picked others (Settings → App defaults → Panels)
	if args, _ := os.ReadFile(filepath.Join(filepath.Dir(s.cfg.ClaudeBin), "phases-args")); !strings.Contains(string(args), "--model sonnet") || !strings.Contains(string(args), "--effort medium") {
		t.Fatalf("read with %q", args)
	}
	ph := v.Phases.List
	if v.Phases.VersionN != 2 || len(ph) != 2 || ph[0].Title != "Build" || ph[0].N != 1 || ph[0].Goal != "make it" || len(ph[0].Steps) != 2 || ph[1].Title != "Ship" || ph[1].Status != "todo" {
		t.Fatalf("phases read: %+v", v.Phases)
	}
	build, ship := ph[0].ID, ph[1].ID

	// the person ticks a step: the phase is started
	c.want("PATCH", "/api/v1/panels/"+id+"/phases/"+itoa(build), map[string]any{"step": 0, "done": true}, 200, nil)
	if v = get(); !v.Phases.List[0].Steps[0].Done || v.Phases.List[0].Status != "started" {
		t.Fatalf("after a tick: %+v", v.Phases.List[0])
	}

	// a conversation on phase 2: told which phase, where the others stand, how to report
	var th struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	c.want("POST", "/api/v1/panels/"+id+"/continue", map[string]any{"text": "Implement phase 2 of this plan: Ship.", "phase_id": ship}, 201, &th)
	if !strings.HasPrefix(th.Title, "Ship · ") {
		t.Fatalf("title %q", th.Title)
	}
	items, _ := s.store.ListItems(context.Background(), th.ID)
	first := ""
	for _, it := range items {
		if it.Kind == "user" {
			first = it.Body
			break
		}
	}
	for _, want := range []string{"Implement phase 2 of this plan: Ship.", "phase 2 of 2", "- [ ] Push c", "copied word for word", "phase_id " + itoa(ship), `1 "Build": started`, "pocket_panel_phase_report", "/panels/" + id} {
		if !strings.Contains(first, want) {
			t.Fatalf("the first message lacks %q:\n%s", want, first)
		}
	}
	if v = get(); v.Phases.List[1].Status != "started" || len(v.Phases.List[1].Threads) != 1 || v.Phases.List[1].Threads[0].ID != th.ID {
		t.Fatalf("after starting: %+v", v.Phases.List[1])
	}
	var where map[string]any
	c.want("GET", "/api/v1/threads/"+th.ID+"/phase", nil, 200, &where)
	if where["title"] != "Ship" || where["n"] != float64(2) || where["of"] != float64(2) || where["panel_id"] != id {
		t.Fatalf("thread phase: %+v", where)
	}

	// an agent reports; pocket_panel_read shows the phases
	_, _, _, tools := agentParent(t, s, u, root, "default")
	if got := tools.call("pocket_panel_phase_report", map[string]any{"phase_id": ship, "state": "maybe", "summary": "x"}, true); got == nil {
		t.Log("refused as it should be")
	}
	tools.call("pocket_panel_phase_report", map[string]any{"phase_id": ship, "state": "partly", "summary": "Pushed c.", "steps_done": []any{"- [ ] push C", 9}, "left": []string{"Write the release notes"}})
	if v = get(); v.Phases.List[1].Report.State != "partly" || v.Phases.List[1].Report.Summary != "Pushed c." || len(v.Phases.List[1].Threads) != 2 {
		t.Fatalf("after the report: %+v", v.Phases.List[1])
	}
	read := tools.call("pocket_panel_read", map[string]any{"panel_id": id})
	if list, _ := read["phases"].([]any); len(list) != 2 || !strings.Contains(read["phases_note"].(string), "pocket_panel_phase_report") {
		t.Fatalf("panel read: %+v", read["phases"])
	}

	// the person takes it: the step is ticked, what is left becomes a step
	c.want("POST", "/api/v1/panels/"+id+"/phases/"+itoa(ship)+"/report", map[string]any{"take": true}, 200, nil)
	v = get()
	sp := v.Phases.List[1]
	if sp.Report.State != "" || !sp.Steps[0].Done || len(sp.Steps) != 2 || sp.Steps[1].Text != "Write the release notes" || !sp.Steps[1].Added || sp.Status != "started" {
		t.Fatalf("after taking the report: %+v", sp)
	}

	// a new version of the plan: the phases are read again by themselves (nobody opens the tab);
	// Ship is renamed and keeps its progress, its reworded step stays ticked (the model says it is
	// the same work), Build, gone, stays for what was done on it
	c.want("POST", "/api/v1/panels/"+id+"/versions", map[string]string{"text": "Phase 2 ship only.", "note": "build is done"}, 200, nil)
	deadline := time.Now().Add(20 * time.Second)
	for v = get(); v.Phases.VersionN != 3 || v.Phases.State != "ready"; v = get() {
		if time.Now().After(deadline) {
			t.Fatalf("the phases did not follow the new version: %+v", v.Phases)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(v.Phases.List) != 2 {
		t.Fatalf("after reading again: %+v", v.Phases.List)
	}
	ns, gone := v.Phases.List[0], v.Phases.List[1]
	if ns.ID != ship || ns.Title != "Ship it" || ns.N != 1 || ns.Status != "started" || len(ns.Steps) != 3 || ns.Steps[0].Text != "Push the c change" || !ns.Steps[0].Done || ns.Steps[1].Done || ns.Steps[2].Text != "Write the release notes" || len(ns.Threads) != 2 {
		t.Fatalf("the phase kept: %+v", ns)
	}
	if gone.ID != build || !gone.Gone || gone.N != 0 {
		t.Fatalf("the phase gone: %+v", gone)
	}

	// done by hand; someone else's phase cannot be reported on
	c.want("PATCH", "/api/v1/panels/"+id+"/phases/"+itoa(ship), map[string]any{"status": "done"}, 200, nil)
	if v = get(); v.Phases.List[0].Status != "done" {
		t.Fatalf("status: %+v", v.Phases.List[0])
	}
	c2, u2 := person(t, s, h, "other@example.test", "admin", true)
	_ = c2
	_, _, _, tools2 := agentParent(t, s, u2, root, "default")
	if got := tools2.call("pocket_panel_phase_report", map[string]any{"phase_id": ship, "state": "done", "summary": "mine now"}, true); got != nil && got["ok"] == true {
		t.Fatal("someone else reported on the phase")
	}
	if p2, _ := s.store.PanelPhase(context.Background(), id, ship); p2.Report.State != "" {
		t.Fatalf("someone else's report was saved: %+v", p2.Report)
	}
}

func TestMergePhasesKeepsWork(t *testing.T) {
	old := []*store.PanelPhase{
		{ID: 1, Idx: 0, Title: "Design", Status: "done", Steps: []store.PhaseStep{{Text: "Sketch it", Done: true}}},
		{ID: 2, Idx: 1, Title: "Build", Status: "todo", Steps: []store.PhaseStep{{Text: "Code", Done: false}, {Text: "My own step", Added: true}}},
		{ID: 3, Idx: 2, Title: "Untouched", Status: "todo"},
	}
	got := []readPhase{
		{Title: "Design"}, // the same title, no id given
		{SameAs: 2, Title: "Build it", Steps: []string{"code", "Test"}}, // renamed; "code" = "Code"
		{SameAs: 2, Title: "Duplicate"},                                 // an id twice: a new phase
	}
	out := mergePhases(old, got, map[int64][]string{})
	if len(out) != 3 {
		t.Fatalf("got %d phases: %+v", len(out), out)
	}
	if out[0].ID != 1 || out[0].Status != "done" || len(out[0].Steps) != 0 { // read with no steps: only added ones would stay
		t.Fatalf("design: %+v", out[0])
	}
	b := out[1]
	if b.ID != 2 || b.Title != "Build it" || len(b.Steps) != 3 || b.Steps[0].Text != "code" || b.Steps[2].Text != "My own step" {
		t.Fatalf("build: %+v", b)
	}
	if out[2].ID != 0 || out[2].Title != "Duplicate" {
		t.Fatalf("duplicate id: %+v", out[2])
	}
	// "Untouched" had nothing done: it goes
	for _, ph := range out {
		if ph.ID == 3 {
			t.Fatal("an untouched phase gone from the plan was kept")
		}
	}
}

func TestParsePhases(t *testing.T) {
	list, err := parsePhases("```json\n{\"phases\":[{\"title\":\"  A \\n b\",\"steps\":[\"x\",\"\"]},{\"title\":\"\"}]}\n```")
	if err != nil || len(list) != 1 || list[0].Title != "A b" || len(list[0].Steps) != 1 {
		t.Fatalf("%v %+v", err, list)
	}
	if _, err := parsePhases("no json here"); err == nil {
		t.Fatal("no error for an answer without the list")
	}
	if list, err := parsePhases(`{"phases":[]}`); err != nil || len(list) != 0 {
		t.Fatalf("an empty list: %v %+v", err, list)
	}
}

func TestFindStep(t *testing.T) {
	steps := []store.PhaseStep{{Text: "Show the link on the Machines page"}, {Text: "Add a test for the keep-alive timer"}, {Text: "Add a test for the relay"}}
	for text, want := range map[string]int{
		"show the link on the machines page":        0,
		"2. Add a test for the keep-alive timer":    1,
		"- [x] Show the link on the Machines page.": 0,  // a mark in front and a dot after: still that step
		"the link on the Machines page":             0,  // contained in one step
		"Add a test for the":                        -1, // in two steps: no guess
		"short":                                     -1,
		"":                                          -1,
	} {
		if got := findStep(steps, text); got != want {
			t.Errorf("findStep(%q) = %d, want %d", text, got, want)
		}
	}
}

// Settings → App defaults → Panels: the model and effort that read a plan's phases.
func TestPhasesModelSettings(t *testing.T) {
	s, h, _ := testServer(t)
	c, u := person(t, s, h, "phasesettings@example.test", "admin", true)
	c.want("PUT", "/api/v1/settings", map[string]string{"phases_model": "opus", "phases_effort": "low"}, 200, nil)
	st, err := s.store.GetSettings(context.Background(), u.ID)
	if err != nil || st.PhasesModel != "opus" || st.PhasesEffort != "low" {
		t.Fatalf("saved: %q %q %v", st.PhasesModel, st.PhasesEffort, err)
	}
	if code, _ := c.call("PUT", "/api/v1/settings", map[string]string{"phases_effort": "turbo"}); code != 400 {
		t.Fatalf("an unknown effort was taken: %d", code)
	}
	c.want("PUT", "/api/v1/settings", map[string]string{"phases_model": "", "phases_effort": ""}, 200, nil)
	if st, _ = s.store.GetSettings(context.Background(), u.ID); st.PhasesModel != "" || st.PhasesEffort != "" {
		t.Fatalf("back to the defaults: %q %q", st.PhasesModel, st.PhasesEffort)
	}
}

// Every kind's last summary ends with a plan in phases (Refine's outcome is
// the plan itself), so any finished panel can be implemented a phase at a time.
func TestEveryKindEndsWithAPlan(t *testing.T) {
	for _, k := range panelKinds {
		if k.ID == "refine" {
			continue
		}
		last := k.Stages[len(k.Stages)-1]
		if last.Who != "chair" || !strings.Contains(last.Prompt, "## Plan") || !strings.Contains(last.Prompt, "### Phase N") {
			t.Errorf("%s: its last step does not end with a plan in phases", k.ID)
		}
	}
	if k, ok := panelKindByID("debug-panel"); !ok || k.ID != "debug" || !panelWorktreeKind(k.ID) || panelWorktreeKind("council") {
		t.Fatalf("debug kind: %+v %v", k, ok)
	}
}

// A council's outcome has phases too: read from the outcome once it is done,
// and a phase started from it carries the outcome and the phase's brief.
func TestOutcomePhases(t *testing.T) {
	fastPanels(t)
	s, h, root := testServer(t)
	c, _ := person(t, s, h, "outcome@example.test", "admin", true)
	fakeClaude(t, s, root)
	if err := os.WriteFile(s.cfg.ClaudeBin, []byte(panelClaude), 0700); err != nil {
		t.Fatal(err)
	}
	type view struct {
		ID     string `json:"id"`
		Phases *struct {
			VersionN int    `json:"version_n"`
			PlanN    int    `json:"plan_n"`
			State    string `json:"state"`
			Error    string `json:"error"`
			List     []struct {
				ID    int64  `json:"id"`
				Title string `json:"title"`
			} `json:"list"`
		} `json:"phases"`
	}
	var v view
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "council", "question": "Should we rewrite it?", "depth": "quick", "cwd": root,
		"seats": []map[string]any{{"provider": "claude", "model": "default"}, {"provider": "claude", "model": "default"}},
		"chair": map[string]any{"provider": "claude", "model": "default"}}, 201, &v)
	id := v.ID
	if v.Phases != nil {
		t.Fatalf("phases while running: %+v", v.Phases)
	}
	p := panelDone(t, s, id)
	// the summary writer was asked for the plan
	seats, _ := s.store.PanelSeats(context.Background(), id)
	for _, st := range seats {
		if !st.Chair {
			continue
		}
		items, _ := s.store.ListItems(context.Background(), st.ThreadID)
		asked := ""
		for _, it := range items {
			if it.Kind == "user" {
				asked += it.Body
			}
		}
		if !strings.Contains(asked, "## Plan") {
			t.Fatalf("the summary writer was not asked for a plan:\n%s", asked)
		}
	}
	get := func() view {
		var x view
		c.want("GET", "/api/v1/panels/"+id, nil, 200, &x)
		return x
	}
	if v = get(); v.Phases == nil || v.Phases.State != "" || v.Phases.PlanN == 0 {
		t.Fatalf("done, before reading: %+v (result %q)", v.Phases, p.Result)
	}
	c.want("POST", "/api/v1/panels/"+id+"/phases/read", nil, 200, nil)
	deadline := time.Now().Add(20 * time.Second)
	for v = get(); v.Phases.State != "ready"; v = get() {
		if v.Phases.State == "failed" || time.Now().After(deadline) {
			t.Fatalf("reading: %+v", v.Phases)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if v.Phases.VersionN != v.Phases.PlanN || len(v.Phases.List) != 2 || v.Phases.List[0].Title != "Build" {
		t.Fatalf("phases: %+v", v.Phases)
	}
	ship := v.Phases.List[1].ID
	var th struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	c.want("POST", "/api/v1/panels/"+id+"/continue", map[string]any{"phase_id": ship}, 201, &th)
	if !strings.HasPrefix(th.Title, "Ship · ") {
		t.Fatalf("title %q", th.Title)
	}
	items, _ := s.store.ListItems(context.Background(), th.ID)
	first := ""
	for _, it := range items {
		if it.Kind == "user" {
			first = it.Body
			break
		}
	}
	for _, want := range []string{"<pocket-panel-report", "Implement this phase of the plan.", "phase 2 of 2", "phase_id " + itoa(ship), "pocket_panel_phase_report"} {
		if !strings.Contains(first, want) {
			t.Fatalf("the first message lacks %q:\n%s", want, first)
		}
	}
	if ph, _ := s.store.PanelPhase(context.Background(), id, ship); ph.Status != "started" {
		t.Fatalf("phase not started: %+v", ph)
	}
	// a reading a restart cut off stays "reading" in the database with no reader:
	// resuming after the restart reads it again
	ctx := context.Background()
	if err := s.store.SetPanelPhaseRead(ctx, &store.PhaseRead{PanelID: id, VersionN: v.Phases.PlanN, State: "reading"}); err != nil {
		t.Fatal(err)
	}
	s.resumePhaseReads(ctx)
	deadline = time.Now().Add(20 * time.Second)
	for v = get(); v.Phases.State != "ready"; v = get() {
		if v.Phases.State == "failed" || time.Now().After(deadline) {
			t.Fatalf("resumed reading: %+v", v.Phases)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// and so does opening the tab (no force): "reading" with no reader is not taken as busy
	if err := s.store.SetPanelPhaseRead(ctx, &store.PhaseRead{PanelID: id, VersionN: v.Phases.PlanN, State: "reading"}); err != nil {
		t.Fatal(err)
	}
	c.want("POST", "/api/v1/panels/"+id+"/phases/read", nil, 200, nil)
	deadline = time.Now().Add(20 * time.Second)
	for v = get(); v.Phases.State != "ready"; v = get() {
		if v.Phases.State == "failed" || time.Now().After(deadline) {
			t.Fatalf("reading again: %+v", v.Phases)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// a Debug panel needs the project folder (each participant gets a worktree of it)
	c.want("POST", "/api/v1/panels", map[string]any{"kind": "debug", "question": "It crashes", "seats": []map[string]any{{"provider": "claude", "model": "default"}}}, 400, nil)
}
