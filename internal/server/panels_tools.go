package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	"github.com/google/uuid"
)

// The pocket_panel_* tools: an agent puts a question to a panel of models
// (panels.go) the way the person does from the Panels page. Starting one
// asks the person first, like starting another agent.

const panelToolsInstructions = ` Panels: with pocket_panel_start you put one question to several AI models at once (the person's other agents and models), run by Pocket AI in rounds: "ask" (same question, answers compared and merged), "brainstorm", "council" (they judge a plan or idea and criticise each other blind), "refine" (judge, rewrite and judge again; keeps versions), "debate" (two sides, a judge), "review" (a second opinion on an answer, plan or change), "research" (web research with sources, fact-checked) and "security" (a blue and a red team audit). Every panel's outcome ends with a plan of work in phases. Use it when the person asks for other models' views, a council, a debate or a second opinion, or on their "/council"-style commands; not on your own for ordinary work, since it uses several models' quota. The participants do not see this conversation: write the question and the material out in full. It asks the person first unless they always allow it; then wait for the outcome with pocket_panel_wait. A plan the person refined in a panel lives there with its versions: when they refer to it by name ("implement phase 1 of the machine link plan"), read its current version with pocket_panel_read (query = words from its name); a link to a panel in their message already comes with that text. Such a plan has phases the person tracks: when you work on one, report on it with pocket_panel_phase_report when it is finished or you stop.`

func panelToolDefs() []struct {
	name, description, schema string
	read                      bool
} {
	return []struct {
		name, description, schema string
		read                      bool
	}{
		{"pocket_panel_start", "Put one question to a panel of several AI models (the person's agents and models), run by Pocket AI in rounds; one model writes the summary. The person approves the start unless they always allow it, and sees every answer on the panel's page. The participants do not see this conversation, so question and material must be complete. Returns its panel_id: wait for the outcome with pocket_panel_wait (or it comes back to you as a message when it finishes).", `{"type":"object","properties":{
"kind":{"type":"string","enum":["ask","brainstorm","council","refine","debate","review","research","security"],"description":"refine: they judge a plan or text (material), an editor model rewrites it from their verdicts, they judge the rewrite again; the outcome is the improved version in full. ask: the same question to all, answers compared and merged. brainstorm: ideas, built on each other, grouped. council: they judge a plan or idea from different points of view and criticise each other without seeing who wrote what. debate: two sides are assigned and argue, a judge rules. review: a second opinion on an answer, plan or change (material). research: they research the question on the web with sources, fact-check each other, one writes a cited report. security: a blue and a red team audit the folder or the material, cross-examine each other's findings; confirmed, disputed and needs-a-person findings with a fix plan."},
"question":{"type":"string","maxLength":20000,"description":"What they are asked, written so that a model without this conversation understands it (refine, review: what to pay attention to)."},
"material":{"type":"string","maxLength":200000,"description":"What is judged or reviewed, in full: the plan, the idea, the answer, the diff, the background. They can also read files in this conversation's folder."},
"depth":{"type":"string","enum":["quick","standard","deep"],"description":"quick: one round and the summary. standard (default): they also see and answer each other. deep: one more round to revise; slower, more quota."},
"title":{"type":"string","maxLength":120},
"report":{"type":"boolean","description":"Send the outcome to this conversation as a message when it finishes (default true)."},
"draw":{"type":"boolean","description":"The participants also draw their ideas as pictures (SVG sketches the person sees on the panel page). Use it for anything visual: icons, logos, layouts, screens, diagrams."}
},"required":["kind","question"]}`, false},
		{"pocket_panel_wait", "Wait until a panel started from this conversation has finished, up to timeout_seconds (default 300, at most 600). Returns its state, who took part and, when finished, the outcome. Call again to wait longer: a standard panel takes a few minutes.", `{"type":"object","properties":{"panel_id":{"type":"string"},"timeout_seconds":{"type":"integer","minimum":1,"maximum":600}},"required":["panel_id"]}`, true},
		{"pocket_panel_phase_report", "Report on the phase of a plan you work on (a plan the person keeps in a Refine panel; the message that started your conversation, or pocket_panel_read, gives its phase_id). Call it when the phase is finished, or when you stop before it is: the person sees it on the plan's Phases tab and confirms it, so they know what is done and what to start next.", `{"type":"object","properties":{
"phase_id":{"type":"integer"},
"state":{"type":"string","enum":["done","partly","blocked"],"description":"done: everything in the phase is done and checked. partly: some of it. blocked: you cannot go on without the person or something else."},
"summary":{"type":"string","maxLength":4000,"description":"What you did and how you checked it, in a few sentences; for blocked, what is in the way."},
"steps_done":{"type":"array","items":{"type":"string","maxLength":300},"maxItems":40,"description":"The phase's steps that are now done, each copied word for word from the phase's step list."},
"left":{"type":"array","items":{"type":"string","maxLength":300},"maxItems":20,"description":"What is still to do in this phase, one short line each (empty when done)."}
},"required":["phase_id","state","summary"]}`, false},
		{"pocket_panel_phase_issue", "Link a phase of a plan (its phase_id) to the issue you filed it as in Pocket Projects, so the plan's Phases tab shows and opens it.", `{"type":"object","properties":{
"phase_id":{"type":"integer"},
"ref":{"type":"string","maxLength":20,"description":"The issue's identifier, like WEB-12."},
"url":{"type":"string","maxLength":600,"description":"The issue's item_url."},
"workspace":{"type":"string","maxLength":253}
},"required":["phase_id","ref"]}`, false},
		{"pocket_panel_read", "Read one of the person's panels by its id or by words from its name: its state and outcome. For a plan or text they refined in a panel it returns the current version in full (or an earlier one with version), which is what they mean by \"the plan\" they worked on in Panels.", `{"type":"object","properties":{"panel_id":{"type":"string"},"query":{"type":"string","maxLength":120,"description":"Words from the panel's name, instead of its id."},"version":{"type":"integer","minimum":1,"description":"An earlier version instead of the current one."}}}`, true},
	}
}

// panelToolList is the panel tools as tool definitions.
func panelToolList() []askTool {
	out := []askTool{}
	for _, d := range panelToolDefs() {
		t := askTool{Name: d.name, Description: d.description, InputSchema: json.RawMessage(d.schema)}
		t.Annotations.ReadOnly = d.read
		if d.name == "pocket_panel_start" {
			t.Meta.App, t.Meta.Kind = "ai", "add" // "Always allow… everything new in AI" covers it
		}
		out = append(out, t)
	}
	return out
}

func panelTool(name string) askTool {
	for _, t := range panelToolList() {
		if t.Name == name {
			return t
		}
	}
	return askTool{Name: name}
}

// panelState is a panel as an agent is told about it.
func (s *Server) panelState(ctx context.Context, p *store.Panel, answersToo bool) map[string]any {
	seats, _ := s.store.PanelSeats(ctx, p.ID)
	answers, _ := s.store.PanelAnswers(ctx, p.ID)
	who := []map[string]any{}
	latest := map[int64]*store.PanelAnswer{}
	for _, a := range answers {
		if cur := latest[a.SeatID]; cur == nil || a.Stage > cur.Stage {
			latest[a.SeatID] = a
		}
	}
	for _, st := range seats {
		if st.Chair {
			continue
		}
		m := map[string]any{"participant": seatWho(st), "state": st.State}
		if st.Error != "" {
			m["error"] = st.Error
		}
		if a := latest[st.ID]; a != nil && answersToo {
			m["latest_answer"] = tailHead(a.Text, 6000)
		}
		who = append(who, m)
	}
	out := map[string]any{"panel_id": p.ID, "kind": p.Kind, "title": p.Title, "state": p.Status, "finished": p.Status != "running",
		"participants": who, "url": firstNonEmpty(s.publicURL("/panels/"+p.ID), "/panels/"+p.ID)}
	if p.Status == "running" && p.Stage < len(p.Spec.Stages) {
		out["step"] = fmt.Sprintf("%d of %d: %s", p.Stage+1, len(p.Spec.Stages), p.Spec.Stages[p.Stage].Name)
	}
	if p.Status != "running" {
		if p.Error != "" {
			out["error"] = p.Error
		}
		out["outcome"] = panelOutcome(p, seats, answers, 24000)
	}
	return out
}

func (s *Server) callPanelTool(ctx, session context.Context, owner *store.User, t *store.Thread, sink *runSink, name string, raw json.RawMessage) json.RawMessage {
	if t.Source == "panel" {
		return toolFailure("A panel's participant cannot start a panel")
	}
	if name == "pocket_panel_phase_report" {
		return s.phaseReportTool(ctx, owner, t, raw)
	}
	if name == "pocket_panel_phase_issue" {
		return s.phaseIssueTool(ctx, owner, raw)
	}
	mine := func(id string) (*store.Panel, error) {
		p, err := s.store.GetPanel(ctx, owner.ID, strings.TrimSpace(id))
		if err != nil || p.FromThreadID != t.ID {
			return nil, errors.New("No panel with that id was started from this conversation")
		}
		return p, nil
	}
	switch name {
	case "pocket_panel_start":
		var in struct {
			Kind     string `json:"kind"`
			Question string `json:"question"`
			Material string `json:"material"`
			Depth    string `json:"depth"`
			Title    string `json:"title"`
			Report   *bool  `json:"report"`
			Draw     bool   `json:"draw"`
		}
		if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.Question) == "" && strings.TrimSpace(in.Material) == "" {
			return toolFailure("Write the question")
		}
		kind, ok := panelKindByID(in.Kind)
		if !ok || panelWorktreeKind(kind.ID) {
			return toolFailure("kind must be one of ask, brainstorm, council, refine, debate, review, research, security")
		}
		if s.agentDepth(ctx, t) >= agentMaxDepth {
			return toolFailure("An agent started by another agent cannot start a panel")
		}
		if list, err := s.store.PanelsFrom(ctx, t.ID); err == nil {
			running := 0
			for _, p := range list {
				if p.Status == "running" {
					running++
				}
			}
			if running >= 2 {
				return toolFailure("Two panels from this conversation are still running; wait for one with pocket_panel_wait")
			}
		}
		start := panelStart{Kind: kind.ID, Question: in.Question, Material: in.Material, Depth: in.Depth, Title: in.Title, FromThreadID: t.ID, Report: in.Report == nil || *in.Report, Draw: in.Draw}
		seats, chair, access := s.defaultSeats(ctx, owner)
		// never freer than this conversation's own agent
		capLevel, known := modeLevel[t.Mode]
		if !known {
			capLevel = 1
		}
		start.accessCap = &capLevel
		if panelAccessLevel[access] > capLevel {
			access = map[bool]string{true: "auto", false: ""}[capLevel >= panelAccessLevel["auto"]]
		}
		names := []string{}
		for _, sp := range seats {
			st := store.PanelSeat{PanelSeatSpec: sp}
			names = append(names, seatWho(&st))
		}
		if len(seats) < 2 && kind.ID != "review" || len(seats) == 0 {
			return toolFailure("A panel needs at least two agents or models that work on this server, and only " + fmt.Sprint(len(seats)) + " does. The person can set up a line-up on the Panels page.")
		}
		tool := panelTool(name)
		preview := map[string]any{
			"panel":        kind.Name + " · " + panelDepthNames[panelDepth(in.Depth)],
			"participants": strings.Join(names, "; "),
			"question":     tailHead(in.Question, 3000),
		}
		preview["they may"] = map[string]string{"": "only look (read-only)", "auto": "work on their own, each in its automatic mode", "full": "do anything without asking (full access)"}[access]
		if chair != nil {
			st := store.PanelSeat{PanelSeatSpec: *chair}
			st.Role = ""
			preview["summary by"] = seatWho(&st)
		}
		if m := strings.TrimSpace(in.Material); m != "" {
			preview["material"] = tailHead(m, 3000)
		}
		pv, _ := json.Marshal(preview)
		req := agent.Request{ID: "ask-" + uuid.NewString(), Type: "permission", ToolName: tool.Name, Title: "Start a panel of models", Input: pv, Status: "pending",
			ForID: owner.ID, App: tool.Meta.App, Kind: tool.Meta.Kind}
		match := awayMatch(tool.Name, raw)
		switch s.approveChange(ctx, session, t, sink, owner.ID, tool, req, match) {
		case "allow":
		case "defer":
			s.saveDeferred(t.ID, req, owner.ID, match)
			return toolFailure(awayDeferText)
		default:
			return toolFailure("The person did not approve starting this panel. Nothing was started.")
		}
		p, err := s.startPanel(context.WithoutCancel(ctx), owner, start)
		if err != nil {
			return toolFailure(err.Error())
		}
		out := s.panelState(ctx, p, false)
		out["next"] = "Wait for the outcome with pocket_panel_wait (a standard panel takes a few minutes)."
		return toolResult(out, false)
	case "pocket_panel_wait":
		var in struct {
			ID      string `json:"panel_id"`
			Timeout int    `json:"timeout_seconds"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return toolFailure("Give panel_id")
		}
		p, err := mine(in.ID)
		if err != nil {
			return toolFailure(err.Error())
		}
		if in.Timeout <= 0 {
			in.Timeout = 300
		}
		if in.Timeout > agentWaitMax {
			in.Timeout = agentWaitMax
		}
		defer s.panelWaitOn(p.ID)()
		deadline := time.After(time.Duration(in.Timeout) * time.Second)
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			fresh, err := s.store.GetPanelAny(ctx, p.ID)
			if err != nil {
				return toolFailure("The panel was deleted")
			}
			if fresh.Status != "running" {
				return toolResult(s.panelState(ctx, fresh, false), false)
			}
			select {
			case <-tick.C:
			case <-deadline:
				out := s.panelState(ctx, fresh, false)
				out["timed_out"] = true
				out["note"] = "Not finished yet. Wait again; its outcome still comes as a message unless you are waiting for it."
				return toolResult(out, false)
			case <-ctx.Done():
				return toolFailure("The wait was cancelled")
			case <-session.Done():
				return toolFailure("The wait was cancelled")
			}
		}
	case "pocket_panel_read":
		var in struct {
			ID      string `json:"panel_id"`
			Query   string `json:"query"`
			Version int    `json:"version"`
		}
		if json.Unmarshal(raw, &in) != nil || strings.TrimSpace(in.ID) == "" && strings.TrimSpace(in.Query) == "" {
			return toolFailure("Give panel_id, or query (words from its name)")
		}
		// any of the person's panels: a plan they refined is theirs to use anywhere
		var p *store.Panel
		if id := strings.TrimSpace(in.ID); id != "" {
			got, err := s.store.GetPanel(ctx, owner.ID, id)
			if err != nil {
				return toolFailure("The person has no panel with that id")
			}
			p = got
		} else {
			list, _ := s.store.PanelsByTitle(ctx, owner.ID, strings.TrimSpace(in.Query), 8)
			switch len(list) {
			case 0:
				return toolFailure("No panel of the person's has a name like that")
			case 1:
				p = list[0]
			default:
				found := []map[string]any{}
				for _, x := range list {
					found = append(found, map[string]any{"panel_id": x.ID, "title": x.Title, "kind": x.Kind, "state": x.Status, "updated_at": x.UpdatedAt})
				}
				return toolResult(map[string]any{"several": found, "note": "Several match: read the one meant with its panel_id, or ask the person which."}, false)
			}
		}
		out := s.panelState(ctx, p, !hasVersions(p))
		if list := s.panelVersions(ctx, p); len(list) > 0 {
			v := list[len(list)-1]
			for _, x := range list {
				if x.N == in.Version {
					v = x
				}
			}
			delete(out, "outcome")
			out["version"], out["versions"], out["current_version"] = v.N, len(list), list[len(list)-1].N
			out["text"] = tailHead(v.Text, 120000)
			if phases := s.phasesForAgent(ctx, p); len(phases) > 0 {
				out["phases"] = phases
				out["phases_note"] = "The person tracks the plan by these phases. When you work on one, report on it with pocket_panel_phase_report (its phase_id) when it is finished or you stop."
			}
			if v.Note != "" {
				out["what_changed"] = tailHead(v.Note, 6000)
			}
		} else if phases := s.phasesForAgent(ctx, p); len(phases) > 0 { // an outcome that ends with a plan
			out["phases"] = phases
			out["phases_note"] = "The person tracks the plan at the end of this outcome by these phases. When you work on one, report on it with pocket_panel_phase_report (its phase_id) when it is finished or you stop."
		}
		return toolResult(out, false)
	}
	return toolFailure("Unknown panel tool")
}
