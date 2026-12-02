package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// PanelsScope is the Core link scope for putting a question to a panel of the
// person's models from another Pocket app (a plan in Pocket Projects, a draft
// in Pocket Docs, …). The panel runs on the person's default line-up and they
// read every answer in Pocket AI. With a folder (cwd, host_id) the participants
// on that machine may look at it (never change it): an issue's code folder.
const PanelsScope = "panels:write"

// panelCaller authenticates an app acting for a person with panels:write.
func (s *Server) panelCaller(w http.ResponseWriter, r *http.Request) (*store.User, string) {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer pcx_") || !s.core.Configured() {
		writeErr(w, http.StatusUnauthorized, "a Pocket Core app-link token is required")
		return nil, ""
	}
	in, err := s.core.Introspect(r.Context(), strings.TrimPrefix(h, "Bearer "))
	if err != nil || in == nil || !in.Active || !in.Delegated() || in.Audience != "ai" || !in.HasScope(PanelsScope) ||
		in.User == nil || in.User.Email == "" || in.App == nil || in.App.Slug == "" {
		writeErr(w, http.StatusForbidden, "Pocket AI panel link rejected")
		return nil, ""
	}
	u, err := s.coreIdentityUser(r.Context(), in)
	if err != nil {
		s.fail(w, err, "resolve AI identity")
		return nil, ""
	}
	return u, strings.ToLower(in.App.Slug)
}

// linkPanel is a panel as the app that started it sees it.
type linkPanel struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Status   string `json:"status"` // running | done | failed | stopped
	Step     string `json:"step,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	Error    string `json:"error,omitempty"`
	URL      string `json:"url"`
	Finished bool   `json:"finished"`
}

func (s *Server) linkPanelOf(r *http.Request, p *store.Panel) linkPanel {
	out := linkPanel{ID: p.ID, Kind: p.Kind, Title: p.Title, Status: p.Status, Error: p.Error, Finished: p.Status != "running",
		URL: firstNonEmpty(s.publicURL("/panels/"+p.ID), "/panels/"+p.ID)}
	if p.Status == "running" && p.Stage < len(p.Spec.Stages) {
		out.Step = p.Spec.Stages[p.Stage].Name
	}
	if out.Finished {
		seats, _ := s.store.PanelSeats(r.Context(), p.ID)
		answers, _ := s.store.PanelAnswers(r.Context(), p.ID)
		out.Outcome = panelOutcome(p, seats, answers, 60000)
	}
	return out
}

// handleLinkStartPanel starts a panel for the person on their default line-up.
//
//	POST /api/v1/link/panels {kind: ask|brainstorm|council|refine|debate|review, question, material?, depth?, title?, cwd?, host_id?}
func (s *Server) handleLinkStartPanel(w http.ResponseWriter, r *http.Request) {
	u, app := s.panelCaller(w, r)
	if u == nil {
		return
	}
	var in struct {
		Kind     string `json:"kind"`
		Question string `json:"question"`
		Material string `json:"material"`
		Depth    string `json:"depth"`
		Title    string `json:"title"`
		Cwd      string `json:"cwd"`
		HostID   int64  `json:"host_id"` // 0 = this server
		// PRs: pull requests to read for the panel (gh pr view + diff on the
		// folder's machine, where the person's GitHub login is); at most 3
		PRs []string `json:"prs"`
		// Draft: prepare it only; the person opens the start sheet filled in
		// with it (url), changes the question and the participants, and starts it
		Draft bool `json:"draft"`
		// the item it is about (an issue): conversations started from the panel belong to it,
		// with system as their hidden context (the team's instructions and memory)
		Ref      string `json:"ref"`
		RefURL   string `json:"ref_url"`
		RefLabel string `json:"ref_label"`
		System   string `json:"system"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&in) != nil {
		writeErr(w, http.StatusBadRequest, "invalid panel")
		return
	}
	kind, ok := panelKindByID(in.Kind)
	if !ok || panelWorktreeKind(kind.ID) {
		writeErr(w, http.StatusBadRequest, "kind must be one of ask, brainstorm, council, refine, debate, review, research, security")
		return
	}
	var link *store.PanelLink
	if ref := oneLine(in.Ref, 80); ref != "" {
		if len(in.System) > 64<<10 {
			writeErr(w, http.StatusBadRequest, "system is too long (64 KB at most)")
			return
		}
		if in.RefURL != "" {
			if pu, err := url.Parse(in.RefURL); err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" {
				writeErr(w, http.StatusBadRequest, "ref_url must be an http(s) address")
				return
			}
		}
		link = &store.PanelLink{Source: app, Ref: ref, RefURL: strings.TrimSpace(in.RefURL), RefLabel: oneLine(in.RefLabel, 140), System: strings.TrimSpace(in.System)}
	}
	if in.Draft {
		s.linkPanelDraft(w, r, u, app, kind.ID, in.Question, in.Material, in.Title, in.Cwd, in.HostID, in.PRs, link)
		return
	}
	// one app does not run a person's quota dry: two of its panels at a time
	if list, err := s.store.ListPanels(r.Context(), u.ID, 50); err == nil {
		running := 0
		for _, p := range list {
			if p.Status == "running" && p.Spec.App == app {
				running++
			}
		}
		if running >= 2 {
			writeErr(w, http.StatusTooManyRequests, "two panels from this app are still running")
			return
		}
	}
	start := panelStart{Kind: kind.ID, Question: in.Question, Material: in.Material, Depth: in.Depth, Title: oneLine(in.Title, 140), App: app, link: link}
	if len(in.PRs) > 3 {
		writeErr(w, http.StatusBadRequest, "at most 3 pull requests")
		return
	}
	for _, pr := range in.PRs {
		if !prURLRe.MatchString(pr) {
			writeErr(w, http.StatusBadRequest, "not a pull request address: "+oneLine(pr, 200))
			return
		}
	}
	var host *store.Host
	// a folder to look at: on another machine only one the person may use (its ssh account is the boundary)
	if cwd := strings.TrimSpace(in.Cwd); cwd != "" {
		if in.HostID != 0 {
			h, err := s.checkHostUse(r.Context(), u, in.HostID)
			if err != nil {
				s.fail(w, err, "panel machine")
				return
			}
			host = h
			if !strings.HasPrefix(cwd, "/") && cwd != "~" && !strings.HasPrefix(cwd, "~/") {
				writeErr(w, http.StatusBadRequest, "cwd on another machine must be an absolute folder (or ~/…)")
				return
			}
		}
		hostID := in.HostID
		start.Cwd, start.HostID = cwd, &hostID
	}
	if len(in.PRs) > 0 {
		start.Material = strings.TrimSpace(start.Material + "\n\n" + readPRs(r.Context(), host, start.Cwd, in.PRs, 300000-len(start.Material)-2000))
	}
	p, err := s.startPanel(r.Context(), u, start)
	if err != nil {
		s.fail(w, err, "start linked panel")
		return
	}
	writeJSON(w, http.StatusCreated, s.linkPanelOf(r, p))
}

// handleLinkPanel is the state of a panel the app started, with its outcome
// once it has finished.
//
//	GET /api/v1/link/panels/{id}
func (s *Server) handleLinkPanel(w http.ResponseWriter, r *http.Request) {
	u, app := s.panelCaller(w, r)
	if u == nil {
		return
	}
	p, err := s.store.GetPanel(r.Context(), u.ID, chi.URLParam(r, "id"))
	if err != nil {
		// prepared, not started yet
		if d, err := s.store.GetPanelDraft(r.Context(), u.ID, chi.URLParam(r, "id")); err == nil && d.App == app {
			writeJSON(w, http.StatusOK, linkPanel{ID: d.ID, Kind: d.Kind, Title: d.Title, Status: "draft", URL: s.panelDraftURL(d.ID)})
			return
		}
	}
	if err != nil || p.Spec.App != app {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, s.linkPanelOf(r, p))
}

// prURLRe is a GitHub pull request's address (gh reads it).
var prURLRe = regexp.MustCompile(`^https://[A-Za-z0-9.-]+/[^/\s]+/[^/\s]+/pull/[0-9]+/?$`)

// prRead: $1 folder ("" = home), $2 pull request. What it is, then its diff.
const prRead = `cd -- "$1" 2>/dev/null || cd
command -v gh >/dev/null 2>&1 || { echo "gh (GitHub CLI) is not installed on this machine" >&2; exit 3; }
gh pr view "$2" --comments=false || exit 4
echo "<<<pocket-diff>>>"
gh pr diff "$2" --color=never
`

// readPRs reads pull requests with gh on the folder's machine (the person's
// GitHub login there) for a panel's material, within room characters. One it
// cannot read is named with the reason, so the participants can try themselves.
func readPRs(ctx context.Context, h *store.Host, cwd string, prs []string, room int) string {
	var b strings.Builder
	each := room / max(len(prs), 1)
	for _, pr := range prs {
		out, errOut, err := shOn(ctx, h, 90*time.Second, gitEnv+prRead, cwd, pr)
		view, diff, _ := strings.Cut(out, "<<<pocket-diff>>>\n")
		if err != nil && strings.TrimSpace(view) == "" {
			why := firstNonEmpty(oneLine(errOut, 300), err.Error())
			fmt.Fprintf(&b, "## Pull request %s\nPocket AI could not read it with gh: %s. Read it yourself if you can (gh pr view / gh pr diff).\n\n", pr, why)
			continue
		}
		fmt.Fprintf(&b, "## Pull request %s\n%s\n", pr, strings.TrimSpace(clipRunes(view, 20000)))
		if diff = strings.TrimSpace(diff); diff != "" {
			if limit := max(each-len(view)-200, 2000); len(diff) > limit {
				diff = strings.ToValidUTF8(diff[:limit], "") + "\n… (the diff goes on; read the rest with gh pr diff " + pr + ")"
			}
			b.WriteString("### The changes\n```diff\n" + diff + "\n```\n\n")
		} else if err != nil {
			fmt.Fprintf(&b, "(Its diff could not be read: %s)\n\n", firstNonEmpty(oneLine(errOut, 300), err.Error()))
		}
	}
	return b.String()
}

func (s *Server) panelDraftURL(id string) string {
	return firstNonEmpty(s.publicURL("/panels?draft="+id), "/panels?draft="+id)
}

// linkPanelDraft prepares a panel for the person to look over and start:
// the pull requests are read now, so the sheet shows what the panel will get.
func (s *Server) linkPanelDraft(w http.ResponseWriter, r *http.Request, u *store.User, app, kind, question, material, title, cwd string, hostID int64, prs []string, link *store.PanelLink) {
	cwd = strings.TrimSpace(cwd)
	var host *store.Host
	if cwd != "" && hostID != 0 {
		h, err := s.checkHostUse(r.Context(), u, hostID)
		if err != nil {
			s.fail(w, err, "panel machine")
			return
		}
		host = h
	}
	if cwd == "" {
		hostID = 0
	}
	material = strings.TrimSpace(material)
	if len(prs) > 0 {
		material = strings.TrimSpace(material + "\n\n" + readPRs(r.Context(), host, cwd, prs, 300000-len(material)-2000))
	}
	if strings.TrimSpace(question) == "" && material == "" {
		writeErr(w, http.StatusBadRequest, "Write the question first")
		return
	}
	if len(question) > 100000 || len(material) > 300000 {
		writeErr(w, http.StatusBadRequest, "That is too long for a panel")
		return
	}
	d := &store.PanelDraft{ID: uuid.NewString(), UserID: u.ID, App: app, Kind: kind, Title: oneLine(title, 140),
		Question: strings.TrimSpace(question), Material: material, Cwd: cwd, HostID: hostID, Link: link}
	if err := s.store.SavePanelDraft(r.Context(), d); err != nil {
		s.fail(w, err, "panel draft")
		return
	}
	writeJSON(w, http.StatusCreated, linkPanel{ID: d.ID, Kind: d.Kind, Title: d.Title, Status: "draft", URL: s.panelDraftURL(d.ID)})
}

// handlePanelDraft is a prepared panel for the start sheet.
//
//	GET /api/v1/panels/drafts/{id}
func (s *Server) handlePanelDraft(w http.ResponseWriter, r *http.Request) {
	d, err := s.store.GetPanelDraft(r.Context(), userFrom(r.Context()).ID, chi.URLParam(r, "id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "That prepared panel is gone: it was started already or is older than two weeks")
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// handleLinkDeletePanel throws away a panel the app prepared (a draft) or
// started (stopped first when it runs), with its participants' conversations.
//
//	DELETE /api/v1/link/panels/{id}
func (s *Server) handleLinkDeletePanel(w http.ResponseWriter, r *http.Request) {
	u, app := s.panelCaller(w, r)
	if u == nil {
		return
	}
	id := chi.URLParam(r, "id")
	if d, err := s.store.GetPanelDraft(r.Context(), u.ID, id); err == nil && d.App == app {
		if err := s.store.DeletePanelDraft(r.Context(), u.ID, id); err != nil {
			s.fail(w, err, "delete panel draft")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p, err := s.store.GetPanel(r.Context(), u.ID, id)
	if err != nil || p.Spec.App != app {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.deletePanel(r.Context(), p); err != nil {
		s.fail(w, err, "delete linked panel")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleDeletePanelDraft: the person throws a prepared panel away (Discard in the sheet).
func (s *Server) handleDeletePanelDraft(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeletePanelDraft(r.Context(), userFrom(r.Context()).ID, chi.URLParam(r, "id")); err != nil {
		s.fail(w, err, "delete panel draft")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
