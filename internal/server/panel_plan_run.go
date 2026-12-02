package server

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	"github.com/go-chi/chi/v5"
)

// A plan that runs by itself (after claude-octopus's factory and parallel
// modes): Pocket AI starts each phase as its own conversation, takes the
// agent's "done" report (after a check conversation confirms it, when asked
// to), and starts the phases that come next — one after another, or side by
// side for phases that do not wait for each other, each in its own git
// worktree. Anything else — a phase reported partly done or stuck, a failed
// check, a conversation that stops without saying where it stands — pauses the
// run until the person looks at it.

var (
	planEvery    = 20 * time.Second // how often running plans are looked at besides the reports
	planRunsMu   sync.Mutex
	planRuns     = map[panelKey]bool{}
	planCheckRe  = regexp.MustCompile(`(?im)^\W*CHECK\W*:\W*(pass|fail)\b\W*(.*)$`)
	planMaxSides = 4
)

// planSweeper looks at every running plan now and then.
func (s *Server) planSweeper(ctx context.Context) {
	t := time.NewTicker(planEvery)
	defer t.Stop()
	for {
		if list, err := s.store.RunningPlans(ctx); err == nil {
			for _, p := range list {
				s.planKick(p.ID)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// planKick moves a running plan on, in the background (once at a time per
// panel; a kick while it is at it makes it look once more afterwards).
func (s *Server) planKick(id string) {
	key := panelKey{s, id}
	planRunsMu.Lock()
	if _, on := planRuns[key]; on {
		planRuns[key] = true
		planRunsMu.Unlock()
		return
	}
	planRuns[key] = false
	planRunsMu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("plan run crashed", "panel", id, "panic", r)
			}
			planRunsMu.Lock()
			delete(planRuns, key)
			planRunsMu.Unlock()
		}()
		for {
			s.planStep(s.rt.ctx, id)
			planRunsMu.Lock()
			again := planRuns[key]
			planRuns[key] = false
			planRunsMu.Unlock()
			if !again || s.rt.ctx.Err() != nil {
				return
			}
		}
	}()
}

// defaultProvider is the agent the person runs when none is named.
func (s *Server) defaultProvider(ctx context.Context, u *store.User) string {
	if st, err := s.store.GetSettings(ctx, u.ID); err == nil && st.DefaultProvider != "" {
		return st.DefaultProvider
	}
	return "claude"
}

func phaseDone(ph *store.PanelPhase) bool { return ph.Status == "done" || ph.Status == "skipped" }

// planStep looks at every phase of a running plan once and does what is due.
func (s *Server) planStep(ctx context.Context, id string) {
	p, err := s.store.GetPanelAny(ctx, id)
	if err != nil || p.Spec.Run == nil || !p.Spec.Run.On || p.Spec.Run.Paused != "" {
		return
	}
	run := p.Spec.Run
	owner, err := s.store.GetUser(ctx, p.UserID)
	if err != nil || !owner.MayRun() {
		s.planPause(ctx, p, "You may no longer run agents on this server")
		return
	}
	unlock := s.lockPanel(p.ID)
	defer unlock()
	if fresh, err := s.store.GetPanelAny(ctx, id); err == nil { // as it is now, under the lock
		p, run = fresh, fresh.Spec.Run
		if run == nil || !run.On || run.Paused != "" {
			return
		}
	}
	all, err := s.store.PanelPhases(ctx, p.ID)
	if err != nil {
		return
	}
	plan := []*store.PanelPhase{}
	for _, ph := range all {
		if !ph.Gone {
			plan = append(plan, ph)
		}
	}
	if len(plan) == 0 {
		s.planPauseLocked(ctx, p, "The plan has no phases to run")
		return
	}
	threads, _ := s.store.PanelPhaseThreads(ctx, p.ID)
	num := map[int64]int{}
	done := map[int64]bool{}
	for i, ph := range plan {
		num[ph.ID] = i + 1
		done[ph.ID] = phaseDone(ph)
	}
	name := func(ph *store.PanelPhase) string {
		return fmt.Sprintf("Phase %d \"%s\"", num[ph.ID], oneLine(ph.Title, 80))
	}
	live := func(tid string) (bool, error) {
		th, err := s.store.GetThreadAny(ctx, tid)
		if err != nil || th.UserID != p.UserID {
			return false, fmt.Errorf("its conversation was deleted")
		}
		return !s.agentState(ctx, th, false).Finished, nil
	}
	save := func(ph *store.PanelPhase) { _ = s.store.SavePanelPhase(ctx, ph) }
	pause := ""
	running := 0
	busy := map[int64]bool{}
	for _, ph := range plan {
		if done[ph.ID] {
			continue
		}
		// a check on it is under way
		if c := ph.Check; c != nil && c.State == "working" {
			on, err := live(c.ThreadID)
			if err != nil {
				c.State, c.Note = "fail", "Its check conversation was deleted"
				save(ph)
				pause = name(ph) + ": its check conversation was deleted"
				continue
			}
			if on {
				running++
				busy[ph.ID] = true
				continue
			}
			reply, _, _ := s.store.LastReply(ctx, c.ThreadID)
			verdict, note := planCheckVerdict(reply)
			c.At = store.Now()
			if verdict == "pass" {
				c.State, c.Note = "pass", note
				takePhaseReport(ph)
				ph.Report, ph.Status = store.PhaseReport{}, "done"
				done[ph.ID] = true
				save(ph)
				continue
			}
			c.State, c.Note = "fail", firstNonEmpty(note, "the check did not say it passes")
			save(ph)
			pause = name(ph) + " did not pass its check: " + oneLine(c.Note, 300)
			continue
		}
		switch ph.Report.State {
		case "done":
			if run.Check {
				if err := s.planCheck(ctx, owner, p, plan, ph, num[ph.ID]); err != nil {
					pause = name(ph) + ": its check could not start: " + oneLine(err.Error(), 200)
				} else {
					running++
					busy[ph.ID] = true
				}
				save(ph)
				continue
			}
			takePhaseReport(ph)
			ph.Report, ph.Status = store.PhaseReport{}, "done"
			done[ph.ID] = true
			save(ph)
			continue
		case "partly", "blocked":
			word := map[string]string{"partly": "is partly done", "blocked": "is stuck"}[ph.Report.State]
			pause = fmt.Sprintf("%s %s: %s", name(ph), word, oneLine(ph.Report.Summary, 300))
			continue
		}
		// the conversation the run started on it
		if r := ph.Run; r != nil && r.ThreadID != "" {
			on, err := live(r.ThreadID)
			switch {
			case err != nil:
				pause = name(ph) + ": " + err.Error()
			case on:
				running++
				busy[ph.ID] = true
			case !r.Asked: // it ended without a report: asked once
				if th, err := s.store.GetThreadAny(ctx, r.ThreadID); err == nil {
					if _, err := s.postMessage(ctx, owner, th, phaseAskText(ph), nil); err == nil {
						r.Asked = true
						save(ph)
						running++
						busy[ph.ID] = true
						break
					}
				}
				pause = name(ph) + ": its conversation stopped and could not be asked where it stands"
			default:
				pause = name(ph) + ": its conversation stopped without saying where it stands"
			}
			continue
		}
		// one the person started on it by hand, still at work
		for _, tid := range threads[ph.ID] {
			if on, _ := live(tid); on {
				running++
				busy[ph.ID] = true
				break
			}
		}
	}
	finished := true
	for _, ph := range plan {
		finished = finished && done[ph.ID]
	}
	switch {
	case finished:
		run.On, run.Finished = false, store.Now()
		_ = s.store.SavePanel(ctx, p)
		s.panelChanged(p)
		s.log.Info("plan run finished", "panel", p.ID)
		s.notifyUser(ctx, p.UserID, "finished", "The plan is done", oneLine(p.Title, 200)+": every phase is done.", s.publicURL("/panels/"+p.ID))
		return
	case pause != "":
		s.planPauseLocked(ctx, p, pause)
		return
	}
	// start what is due
	room := 1 - running
	if run.Parallel {
		room = max(run.Max, 1) - running
	}
	for i, ph := range plan {
		if room <= 0 {
			break
		}
		if done[ph.ID] || busy[ph.ID] || ph.Report.State != "" || (ph.Run != nil && ph.Run.ThreadID != "") {
			continue
		}
		ready := true
		if run.Parallel {
			for _, dep := range ph.BlockedBy {
				if _, inPlan := num[dep]; inPlan && !done[dep] {
					ready = false
				}
			}
		} else {
			for _, before := range plan[:i] {
				ready = ready && done[before.ID]
			}
		}
		if !ready {
			continue
		}
		if err := s.planStart(ctx, owner, p, plan, ph, num[ph.ID]); err != nil {
			s.planPauseLocked(ctx, p, name(ph)+" could not start: "+oneLine(err.Error(), 300))
			return
		}
		room--
		if !run.Parallel {
			break
		}
	}
	s.panelChanged(p)
}

// planCheckVerdict reads a check conversation's last line: pass or fail, and why.
func planCheckVerdict(reply string) (string, string) {
	m := planCheckRe.FindAllStringSubmatch(reply, -1)
	if len(m) == 0 {
		return "", ""
	}
	last := m[len(m)-1]
	return strings.ToLower(last[1]), strings.TrimSpace(last[2])
}

func phaseAskText(ph *store.PanelPhase) string {
	return fmt.Sprintf("Where does phase \"%s\" stand? Report on it with pocket_panel_phase_report (phase_id %d): state done, partly or blocked; a short summary; in steps_done the steps that are now done, copied word for word from the phase's list; what is still to do. If that tool is not among yours, call it through pocket_call_tool. Do not carry on with the work now unless only the report is missing.", ph.Title, ph.ID)
}

// planStart starts a phase's conversation.
func (s *Server) planStart(ctx context.Context, owner *store.User, p *store.Panel, plan []*store.PanelPhase, ph *store.PanelPhase, n int) error {
	run := p.Spec.Run
	link := "[" + strings.NewReplacer("[", "(", "]", ")").Replace(oneLine(p.Title, 120)) + "](" + firstNonEmpty(s.publicURL("/panels/"+p.ID), "/panels/"+p.ID) + ")"
	var b strings.Builder
	fmt.Fprintf(&b, "Implement phase %d of this plan: %s.\n\n", n, ph.Title)
	b.WriteString(phaseBrief(plan, ph))
	b.WriteString("\n\nThis phase is part of a plan that runs by itself: nobody watches each step, and the next phase starts when you report this one done. So do the whole phase, check it (build it, run the tests, and whatever \"Done when\" names), and only then report done. If you cannot finish it, report partly or blocked with what is in the way: that pauses the run for the person. Do not work on other phases.")
	nt := newThread{Provider: run.Provider, Model: run.Model, Title: oneLine(ph.Title+" · "+p.Title, 140), Cwd: run.Cwd, HostID: run.HostID}
	nt.link = p.Spec.Link
	if run.Access != "" {
		nt.Mode = panelBuildMode(firstNonEmpty(run.Provider, s.defaultProvider(ctx, owner)), run.Access)
	}
	worktree := run.Parallel && run.Cwd != ""
	if worktree {
		nt.Worktree = &newWorktree{Mode: "new", Name: fmt.Sprintf("plan-%s-p%d", p.ID[:6], n)}
		fmt.Fprintf(&b, "\n\nOther phases run at the same time, so you work in your own git worktree of %s, on a branch of your own. When the phase is done and checked, commit on your branch and merge it into %s (git -C %s merge --no-ff <your branch>) — but only when that folder has no uncommitted changes and the merge is clean. Otherwise do not force it: report partly and say that your branch is ready to merge.", run.Cwd, run.Cwd, run.Cwd)
	}
	fmt.Fprintf(&b, "\n\nThe plan: %s", link)
	nt.Text = b.String()
	t, err := s.createThread(ctx, owner, nt, "web", "")
	if err != nil && t == nil {
		return err
	}
	_ = s.store.LinkPhaseThread(ctx, p.ID, ph.ID, t.ID)
	ph.Run = &store.PhaseRunState{ThreadID: t.ID, Worktree: worktree}
	ph.Check = nil
	if ph.Status == "todo" {
		ph.Status = "started"
	}
	s.log.Info("plan run: phase started", "panel", p.ID, "phase", ph.ID, "thread", t.ID)
	return s.store.SavePanelPhase(ctx, ph)
}

// planCheck starts the conversation that checks a phase reported done.
func (s *Server) planCheck(ctx context.Context, owner *store.User, p *store.Panel, plan []*store.PanelPhase, ph *store.PanelPhase, n int) error {
	run := p.Spec.Run
	cwd, host := run.Cwd, run.HostID
	if ph.Run != nil && ph.Run.Worktree {
		if th, err := s.store.GetThreadAny(ctx, ph.Run.ThreadID); err == nil && th.WorktreeID != 0 {
			if wt, err := s.store.GetWorktree(ctx, p.UserID, th.WorktreeID); err == nil {
				cwd, host = wt.Path, th.HostID
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Check whether phase %d of %d of a plan is really done. The agent that worked on it reports it done:\n\n%s\n\n", n, len(plan), tailHead(ph.Report.Summary, 4000))
	fmt.Fprintf(&b, "The phase: %s\n", ph.Title)
	if ph.Goal != "" {
		fmt.Fprintf(&b, "Goal: %s\n", ph.Goal)
	}
	if ph.DoneWhen != "" {
		fmt.Fprintf(&b, "Done when: %s\n", ph.DoneWhen)
	}
	for _, st := range ph.Steps {
		fmt.Fprintf(&b, "- %s\n", st.Text)
	}
	b.WriteString("\nVerify it yourself in this folder instead of trusting the report: read the changes (git log, git diff against where the work started), build it, run the tests and the check \"Done when\" names. Change nothing. Be strict but fair: a missing piece of the phase, a failing test, or work that only pretends counts; style preferences do not.\nEnd with one last line, exactly \"CHECK: pass\" or \"CHECK: fail — <what is missing>\".")
	prov := firstNonEmpty(run.Provider, s.defaultProvider(ctx, owner))
	nt := newThread{Provider: run.Provider, Model: run.Model, Title: oneLine("Check · "+ph.Title+" · "+p.Title, 140), Cwd: cwd, HostID: host, Text: b.String()}
	nt.Mode = panelReadOnlyMode(prov)
	if run.Access != "" {
		nt.Mode = panelBuildMode(prov, run.Access) // to run the tests without asking; told to change nothing
	}
	t, err := s.createThread(ctx, owner, nt, "web", "")
	if err != nil && t == nil {
		return err
	}
	ph.Check = &store.PhaseCheck{ThreadID: t.ID, State: "working", At: store.Now()}
	return nil
}

// planPause stops starting phases until the person looks (and tells them).
func (s *Server) planPause(ctx context.Context, p *store.Panel, why string) {
	unlock := s.lockPanel(p.ID)
	defer unlock()
	if fresh, err := s.store.GetPanelAny(ctx, p.ID); err == nil {
		p = fresh
	}
	s.planPauseLocked(ctx, p, why)
}

func (s *Server) planPauseLocked(ctx context.Context, p *store.Panel, why string) {
	if p.Spec.Run == nil {
		return
	}
	p.Spec.Run.Paused = why
	_ = s.store.SavePanel(ctx, p)
	s.panelChanged(p)
	s.log.Info("plan run paused", "panel", p.ID, "why", why)
	s.notifyUser(ctx, p.UserID, "failed", "The plan's run is paused", oneLine(p.Title+": "+why, 240), s.publicURL("/panels/"+p.ID))
}

// handlePlanRun switches a plan's run on (again, after a pause) or off.
func (s *Server) handlePlanRun(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	var in struct {
		On       bool   `json:"on"`
		Parallel bool   `json:"parallel"`
		Check    bool   `json:"check"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Access   string `json:"access"`
		Cwd      string `json:"cwd"`
		HostID   *int64 `json:"host_id"`
		Max      int    `json:"max"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid request")
		return
	}
	ctx := r.Context()
	u := userFrom(ctx)
	unlock := s.lockPanel(chi.URLParam(r, "id"))
	p := s.panel(w, r)
	if p == nil {
		unlock()
		return
	}
	if !in.On {
		if p.Spec.Run != nil {
			p.Spec.Run.On = false
		}
	} else {
		list, _ := s.store.PanelPhases(ctx, p.ID)
		left := 0
		for _, ph := range list {
			if !ph.Gone && !phaseDone(ph) {
				left++
			}
		}
		if left == 0 {
			unlock()
			writeErr(w, http.StatusBadRequest, map[bool]string{true: "Every phase is done already", false: "Read the plan's phases first (the Phases tab)"}[len(list) > 0])
			return
		}
		run := &store.PlanRun{On: true, Parallel: in.Parallel, Check: in.Check, Provider: in.Provider, Model: in.Model, Access: panelAccess(in.Access),
			Cwd: strings.TrimSpace(firstNonEmpty(in.Cwd, p.Spec.Cwd)), HostID: p.Spec.HostID, Max: min(max(in.Max, 2), planMaxSides), Started: store.Now()}
		if in.HostID != nil {
			run.HostID = *in.HostID
		}
		if run.HostID == 0 && run.Cwd != "" {
			clean, err := s.checkDirFor(ctx, u, run.Cwd)
			if err != nil {
				unlock()
				s.fail(w, err, "plan run")
				return
			}
			run.Cwd = clean
		}
		if run.Parallel && run.Cwd == "" {
			unlock()
			writeErr(w, http.StatusBadRequest, "Side by side needs the project folder: each phase gets its own git worktree of it")
			return
		}
		// phases a stopped run had started and that ended since are asked again, not restarted
		for _, ph := range list {
			if ph.Check != nil && ph.Check.State == "fail" && ph.Report.State == "done" {
				ph.Check = nil // checked again after the person looked
				_ = s.store.SavePanelPhase(ctx, ph)
			}
			if ph.Run != nil && ph.Report.State == "" && !phaseDone(ph) {
				if th, err := s.store.GetThreadAny(ctx, ph.Run.ThreadID); err != nil || s.agentState(ctx, th, false).Finished {
					ph.Run = nil // it ended without finishing the phase: the run starts it again
					_ = s.store.SavePanelPhase(ctx, ph)
				}
			}
		}
		p.Spec.Run = run
	}
	err := s.store.SavePanel(ctx, p)
	unlock()
	if err != nil {
		s.fail(w, err, "plan run")
		return
	}
	s.panelChanged(p)
	if in.On {
		s.planKick(p.ID)
	}
	writeJSON(w, http.StatusOK, s.viewPanel(ctx, p, true))
}
