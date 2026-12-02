package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// A plan's phases filed as issues in Pocket Projects (after claude-octopus's
// work slicing): one issue per phase, "blocked by" the issues of the phases it
// waits for, sub-issues of the panel's issue when the panel is about one.
// Pocket AI does not write to other apps by itself, so a conversation does it
// with the Projects tools (the person approves the changes as usual) and links
// each issue back to its phase with pocket_panel_phase_issue.

var issueRefRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,6}-[1-9][0-9]{0,9}$`)

// phaseIssuesBrief is what the filing conversation is told.
func (s *Server) phaseIssuesBrief(p *store.Panel, list []*store.PanelPhase, team, workspace, link string) (string, int) {
	idx := map[int64]int{}
	n := 0
	for _, ph := range list {
		if !ph.Gone {
			n++
			idx[ph.ID] = n
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "File the phases of this plan as issues in Pocket Projects, one issue per phase. The plan: %s\n\n", link)
	todo := 0
	for _, ph := range list {
		if ph.Gone || ph.Status == "done" || ph.Status == "skipped" {
			continue
		}
		if ph.Issue != nil && ph.Issue.Ref != "" {
			fmt.Fprintf(&b, "## Phase %d: %s — already filed as %s, do not file it again\n\n", idx[ph.ID], ph.Title, ph.Issue.Ref)
			continue
		}
		todo++
		fmt.Fprintf(&b, "## Phase %d: %s (phase_id %d)\n", idx[ph.ID], ph.Title, ph.ID)
		if ph.Goal != "" {
			fmt.Fprintf(&b, "Goal: %s\n", ph.Goal)
		}
		if len(ph.Steps) > 0 {
			b.WriteString("Steps:\n")
			for _, st := range ph.Steps {
				mark := " "
				if st.Done {
					mark = "x"
				}
				fmt.Fprintf(&b, "- [%s] %s\n", mark, st.Text)
			}
		}
		if ph.DoneWhen != "" {
			fmt.Fprintf(&b, "Done when: %s\n", ph.DoneWhen)
		}
		deps := []string{}
		for _, id := range ph.BlockedBy {
			if k := idx[id]; k > 0 {
				deps = append(deps, fmt.Sprintf("phase %d", k))
			}
		}
		if len(deps) > 0 {
			fmt.Fprintf(&b, "Blocked by: %s\n", strings.Join(deps, ", "))
		}
		b.WriteString("\n")
	}
	b.WriteString("How to file them:\n")
	where := "the team the person names; if they have only one team use it, otherwise ask them which (pocket_projects_teams lists them) before creating anything"
	if team != "" {
		where = "team " + team
	}
	if p.Spec.Link != nil && p.Spec.Link.Source == "projects" && p.Spec.Link.Ref != "" {
		where = fmt.Sprintf("the team of %s, each as a sub-issue of it (parent_id %s)", p.Spec.Link.Ref, p.Spec.Link.Ref)
	}
	fmt.Fprintf(&b, "1. Create each issue with pocket_projects_create_issue in %s", where)
	if workspace != "" {
		fmt.Fprintf(&b, ", workspace %s", workspace)
	}
	b.WriteString(". Title: the phase's title. Description in Markdown: the goal, the steps as a checklist, \"Done when\", and a last line linking the plan. Leave state, assignee and dates as the team's defaults unless the person says otherwise. Use a fresh request_id for each issue.\n")
	b.WriteString("2. Then link the dependencies: for every \"Blocked by\", call pocket_projects_relate on the phase's issue with type blocked_by and the issue of the phase it waits for (including phases filed before).\n")
	b.WriteString("3. Link each issue back to its phase: pocket_panel_phase_issue with phase_id, ref (the identifier, like WEB-12) and url (its item_url). If that tool is not among yours, call it through pocket_call_tool.\n")
	b.WriteString("Every change asks the person first unless they always allow it. At the end, list the issues you created with their links, in the plan's order.")
	return b.String(), todo
}

// handleFilePhases starts the conversation that files the phases.
func (s *Server) handleFilePhases(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	p := s.panel(w, r)
	if p == nil {
		return
	}
	var in struct {
		Team      string `json:"team"`
		Workspace string `json:"workspace"`
		Provider  string `json:"provider"`
		Model     string `json:"model"`
	}
	_ = decode(r, &in)
	list, _ := s.store.PanelPhases(r.Context(), p.ID)
	if len(list) == 0 {
		writeErr(w, http.StatusBadRequest, "Read the plan's phases first (the Phases tab)")
		return
	}
	link := firstNonEmpty(s.publicURL("/panels/"+p.ID), "/panels/"+p.ID)
	text, todo := s.phaseIssuesBrief(p, list, oneLine(in.Team, 20), oneLine(in.Workspace, 253), link)
	if todo == 0 {
		writeErr(w, http.StatusBadRequest, "Every phase that is still to do is filed already")
		return
	}
	nt := newThread{Provider: in.Provider, Model: in.Model, Text: text, Title: oneLine("File as issues · "+p.Title, 140)}
	nt.link = p.Spec.Link
	nt.Cwd, nt.HostID = p.Spec.Cwd, p.Spec.HostID
	t, err := s.createThread(r.Context(), userFrom(r.Context()), nt, "web", "")
	if err != nil && t == nil {
		s.fail(w, err, "file phases")
		return
	}
	writeJSON(w, http.StatusCreated, t)
}

// phaseIssueTool: pocket_panel_phase_issue links a phase to the issue it was filed as.
func (s *Server) phaseIssueTool(ctx context.Context, owner *store.User, raw json.RawMessage) json.RawMessage {
	var in struct {
		PhaseID   int64  `json:"phase_id"`
		Ref       string `json:"ref"`
		URL       string `json:"url"`
		Workspace string `json:"workspace"`
	}
	if json.Unmarshal(raw, &in) != nil || in.PhaseID == 0 || !issueRefRe.MatchString(strings.TrimSpace(in.Ref)) {
		return toolFailure("Give phase_id and ref (the issue's identifier, like WEB-12)")
	}
	var panelID string
	if err := s.store.DB.QueryRowContext(ctx, `SELECT panel_id FROM panel_phases WHERE id = ?`, in.PhaseID).Scan(&panelID); err != nil {
		return toolFailure("No phase with that phase_id")
	}
	p, err := s.store.GetPanel(ctx, owner.ID, panelID)
	if err != nil {
		return toolFailure("No phase with that phase_id")
	}
	url := strings.TrimSpace(in.URL)
	if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
		url = ""
	}
	unlock := s.lockPanel(p.ID)
	ph, err := s.store.PanelPhase(ctx, p.ID, in.PhaseID)
	if err == nil {
		ph.Issue = &store.PhaseIssue{Ref: strings.ToUpper(strings.TrimSpace(in.Ref)), URL: oneLine(url, 600), Workspace: oneLine(in.Workspace, 253)}
		err = s.store.SavePanelPhase(ctx, ph)
	}
	unlock()
	if err != nil {
		return toolFailure("It could not be saved")
	}
	s.panelChanged(p)
	return toolResult(map[string]any{"ok": true, "phase": ph.Title, "issue": ph.Issue.Ref}, false)
}
