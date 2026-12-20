package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

// The Core link Pocket AI → Pocket Projects (projects:read). Conversations a
// Projects issue started (source link:projects, source_ref = issue key) are
// grouped by issue in the sidebar and the tab bar while it is on, with each
// issue's title and state read from Projects as the person.
const projectsScope = "projects:read"

var projectsUse = core.Use{App: "projects", Scopes: []string{projectsScope},
	Reason: "Group the conversations your Projects issues started by issue, in the sidebar and the tab bar, with each issue's title and state"}

type projectsPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title,omitempty"`
	State  string `json:"state,omitempty"`
}

type projectsIssue struct {
	Title         string       `json:"title"`
	StateType     string       `json:"state_type"`
	URL           string       `json:"url"`
	TeamName      string       `json:"team_name,omitempty"`
	WorkspaceName string       `json:"workspace_name,omitempty"`
	PRs           []projectsPR `json:"prs,omitempty"`
}

type projectsCached struct {
	at    time.Time
	issue *projectsIssue // nil = not found / no access
}

var (
	projectsCache   sync.Map // email + "\x00" + ref → projectsCached
	projectsRefRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,9}-[0-9]{1,9}$`)
	projectsHostRe  = regexp.MustCompile(`^[a-z0-9.-]+(?::[0-9]+)?$`)
	prNumberRe      = regexp.MustCompile(`/pulls?/([0-9]+)(?:[/?#]|$)`)
	projectsHTTP    = &http.Client{Timeout: 8 * time.Second}
	projectsCacheTT = 2 * time.Minute
)

// parseProjectsRef accepts "ATH-926" or "projects.example.com/ATH-926" and returns
// canonical uppercase ref, lowercase host ("" for own instance), and uppercase key.
func parseProjectsRef(raw string) (canonical, host, key string, ok bool) {
	raw = strings.TrimSpace(raw)
	if h, k, hasHost := strings.Cut(raw, "/"); hasHost {
		h = strings.ToLower(strings.TrimSpace(h))
		k = strings.ToUpper(strings.TrimSpace(k))
		if !projectsHostRe.MatchString(h) || !projectsRefRe.MatchString(k) {
			return "", "", "", false
		}
		return strings.ToUpper(h) + "/" + k, h, k, true
	}
	k := strings.ToUpper(raw)
	if !projectsRefRe.MatchString(k) {
		return "", "", "", false
	}
	return k, "", k, true
}

// GET /projects-link?refs=AS-7,AS-13: is the link on for me, and those issues.
func (s *Server) handleProjectsLink(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	out := map[string]any{"configured": s.core.Configured(), "on": false, "issues": map[string]projectsIssue{}}
	projectsPublicURL := ""
	if s.core.Configured() {
		if o := s.core.OIDC(); o.Issuer != "" {
			out["core_links_url"] = strings.TrimRight(o.Issuer, "/") + "/links"
		}
		if app, err := s.core.Resolve(r.Context(), "projects"); err == nil && app != nil {
			projectsPublicURL = strings.TrimRight(app.PublicURL, "/")
			out["projects_url"] = app.PublicURL
		}
	}
	if !s.core.Configured() {
		out["reason"] = "There is no Pocket Core on this box."
		writeJSON(w, 200, out)
		return
	}
	on, reason := s.core.LinkOn(r.Context(), u.Email, "projects", projectsScope)
	out["on"] = on
	if !on {
		out["reason"] = reason
		writeJSON(w, 200, out)
		return
	}
	// every conversation of mine that belongs to a Projects issue, forks and
	// rewinds included (they inherit the context; their source says "fork")
	threads := map[string]string{}
	orderedRefs := []string{}
	if rows, err := s.store.DB.QueryContext(r.Context(), `SELECT c.thread_id, c.ref FROM thread_context c JOIN threads t ON t.id = c.thread_id
		WHERE t.user_id = ? AND c.source = 'projects' AND c.ref != ''
		ORDER BY t.archived ASC, COALESCE(NULLIF(t.activity_at, ''), t.updated_at) DESC`, u.ID); err == nil {
		for rows.Next() {
			var id, ref string
			if rows.Scan(&id, &ref) == nil {
				uRef := strings.ToUpper(ref)
				threads[id] = uRef
				orderedRefs = append(orderedRefs, uRef)
			}
		}
		rows.Close()
	}
	out["threads"] = threads
	// only the Projects workspaces open in a Projects window are open to
	// Pocket AI: the conversations about the others are paused (Projects
	// refuses their tool calls)
	ws := s.projectsWorkspaces(r.Context(), u.Email)
	if len(ws) > 0 {
		wsMap := map[string]map[string]any{}
		for _, w := range ws {
			if addr := strings.ToLower(strings.TrimSpace(w.Address)); addr != "" {
				entry := map[string]any{"name": w.Name}
				if w.ID > 0 {
					entry["id"] = w.ID
				}
				wsMap[addr] = entry
			}
		}
		out["workspaces"] = wsMap
	}
	if len(ws) > 1 {
		active, own, open := []string{}, "", ""
		for _, w := range ws {
			if w.Active {
				active = append(active, strings.ToLower(w.Address))
				if w.Open || open == "" {
					open = w.Address
				}
			}
			if w.Own {
				own = strings.ToLower(w.Address)
			}
		}
		out["agent_workspace"] = open
		paused := map[string]string{}
		for id, ref := range threads {
			addr := own
			if i := strings.LastIndex(ref, "/"); i > 0 {
				addr = strings.ToLower(ref[:i])
			}
			if len(active) > 0 && !slices.Contains(active, addr) {
				paused[id] = "Paused: " + addr + " isn't open in Pocket Projects (" + strings.Join(active, ", ") + " is), so this conversation can't read or change its tickets. Open " + addr + " in a Projects window to continue with them."
			}
		}
		out["paused"] = paused
	}
	// fresh=AS-7: that issue just changed (the conversation linked a pull
	// request to it), so what is remembered of it is not served
	for i, rawRef := range strings.Split(r.URL.Query().Get("fresh"), ",") {
		if ref, _, _, ok := parseProjectsRef(rawRef); ok && i < 5 {
			projectsCache.Delete(u.Email + "\x00" + ref)
		}
	}
	refs := []string{}
	for _, rawRef := range strings.Split(r.URL.Query().Get("refs"), ",") {
		if ref, _, _, ok := parseProjectsRef(rawRef); ok && !slices.Contains(refs, ref) && len(refs) < 40 {
			refs = append(refs, ref)
		}
	}
	for _, rawRef := range orderedRefs { // most recent unarchived issues first
		if ref, _, _, ok := parseProjectsRef(rawRef); ok && len(refs) < 40 && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	if len(refs) > 0 {
		out["issues"] = s.projectsIssues(r.Context(), u.Email, refs, ws, projectsPublicURL)
	}
	writeJSON(w, 200, out)
}

func (s *Server) projectsIssues(ctx context.Context, email string, refs []string, ws []projectsWorkspace, publicURL string) map[string]projectsIssue {
	got := map[string]projectsIssue{}
	missing := []string{}
	for _, ref := range refs {
		if v, ok := projectsCache.Load(email + "\x00" + ref); ok && time.Since(v.(projectsCached).at) < projectsCacheTT {
			if is := v.(projectsCached).issue; is != nil {
				got[ref] = *is
			}
			continue
		}
		missing = append(missing, ref)
	}
	if len(missing) == 0 {
		return got
	}
	tok, err := s.core.ActAs(ctx, email, "projects", projectsScope)
	if err != nil {
		s.log.Warn("projects link token", "err", err)
		return got
	}
	base := onThisHost(strings.TrimRight(tok.URL, "/"))
	remoteByHost := map[string]projectsWorkspace{}
	for _, w := range ws {
		if w.ID > 0 && w.Address != "" {
			remoteByHost[strings.ToLower(w.Address)] = w
		}
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, ref := range missing {
		_, host, key, ok := parseProjectsRef(ref)
		if !ok {
			continue
		}
		endpoint := base + "/api/v1/issues/" + url.PathEscape(key)
		wsName := ""
		appIssueURL := ""
		if publicURL != "" {
			appIssueURL = publicURL + "/issue/" + url.PathEscape(key)
		}
		if host != "" {
			rem, found := remoteByHost[host]
			if !found {
				continue
			}
			endpoint = base + "/r/" + strconv.FormatInt(rem.ID, 10) + "/api/v1/issues/" + url.PathEscape(key)
			wsName = rem.Name
			if publicURL != "" {
				appIssueURL = publicURL + "/r/" + strconv.FormatInt(rem.ID, 10) + "/issue/" + url.PathEscape(key)
			}
		}
		wg.Add(1)
		go func(ref, endpoint, wsName, appIssueURL string) {
			defer wg.Done()
			is, err := projectsGetIssue(ctx, endpoint, tok.AccessToken)
			if err != nil && is == nil { // network trouble: try again next time
				return
			}
			if is != nil {
				if wsName != "" {
					is.WorkspaceName = wsName
				}
				if appIssueURL != "" {
					is.URL = appIssueURL
				}
			}
			projectsCache.Store(email+"\x00"+ref, projectsCached{at: time.Now(), issue: is})
			if is != nil {
				mu.Lock()
				got[ref] = *is
				mu.Unlock()
			}
		}(ref, endpoint, wsName, appIssueURL)
	}
	wg.Wait()
	return got
}

type projectsWorkspace struct {
	ID      int64  `json:"id,omitempty"`
	Name    string `json:"name,omitempty"`
	Address string `json:"address"`
	Own     bool   `json:"own"`
	Active  bool   `json:"active"` // open to Pocket AI: a Projects window shows it (several may)
	Open    bool   `json:"open"`   // the one looked at last
}

var projectsWS sync.Map // email → projectsWSCached

type projectsWSCached struct {
	at   time.Time
	list []projectsWorkspace
}

// projectsWorkspaces: the person's Projects workspaces and the one open to
// Pocket AI (nil when Projects can't say; then nothing is paused).
func (s *Server) projectsWorkspaces(ctx context.Context, email string) []projectsWorkspace {
	if v, ok := projectsWS.Load(email); ok && time.Since(v.(projectsWSCached).at) < 10*time.Second {
		return v.(projectsWSCached).list
	}
	tok, err := s.core.ActAs(ctx, email, "projects", projectsScope)
	if err != nil {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, onThisHost(strings.TrimRight(tok.URL, "/"))+"/api/v1/workspaces", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "PocketAI/"+Version)
	res, err := projectsHTTP.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	var list []projectsWorkspace
	if res.StatusCode != http.StatusOK || json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20)).Decode(&list) != nil {
		return nil // an older Projects without workspaces
	}
	projectsWS.Store(email, projectsWSCached{at: time.Now(), list: list})
	return list
}

// projectsGetIssue: nil, nil = the issue is gone or not yours.
func projectsGetIssue(ctx context.Context, endpoint, token string) (*projectsIssue, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "PocketAI/"+Version)
	res, err := projectsHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusForbidden {
		return nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("projects: %s", res.Status)
	}
	var raw struct {
		Title     string `json:"title"`
		StateType string `json:"state_type"`
		URL       string `json:"url"`
		Team      *struct {
			Name string `json:"name"`
		} `json:"team"`
		Attachments []struct {
			Kind     string `json:"kind"`
			Title    string `json:"title"`
			Subtitle string `json:"subtitle"`
			URL      string `json:"url"`
			State    string `json:"state"`
		} `json:"attachment_list"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 1<<20)).Decode(&raw); err != nil {
		return nil, err
	}
	is := projectsIssue{Title: raw.Title, StateType: raw.StateType, URL: raw.URL}
	if raw.Team != nil {
		is.TeamName = raw.Team.Name
	}
	seenPR := map[string]bool{}
	for _, a := range raw.Attachments {
		if a.Kind != "pull_request" || a.URL == "" || seenPR[a.URL] {
			continue
		}
		seenPR[a.URL] = true
		var num int
		if m := prNumberRe.FindStringSubmatch(a.URL); len(m) == 2 {
			num, _ = strconv.Atoi(m[1])
		}
		st := strings.ToLower(strings.TrimSpace(a.State))
		if st == "" && a.Subtitle != "" {
			if _, after, ok := strings.Cut(a.Subtitle, "·"); ok {
				st = strings.ToLower(strings.TrimSpace(after))
			}
		}
		is.PRs = append(is.PRs, projectsPR{Number: num, URL: a.URL, Title: a.Title, State: st})
	}
	return &is, nil
}

// onThisHost: Core hands out addresses for its Docker apps
// (host.docker.internal); Pocket AI runs natively on that host, where the
// name does not resolve, so it means 127.0.0.1 here.
func onThisHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() != "host.docker.internal" {
		return raw
	}
	if port := u.Port(); port != "" {
		u.Host = "127.0.0.1:" + port
	} else {
		u.Host = "127.0.0.1"
	}
	return u.String()
}
