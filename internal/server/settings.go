package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/notify"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	core "github.com/abjelosevic88/pocket-homelab-core/sdk"
)

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	st, err := s.store.GetSettings(ctx, u.ID)
	if err != nil {
		s.fail(w, err, "settings")
		return
	}
	writeJSON(w, http.StatusOK, s.publicSettings(ctx, u, st))
}

// publicSettings is the settings object plus a few read-only facts.
func (s *Server) publicSettings(ctx context.Context, u *store.User, st store.Settings) map[string]any {
	out := map[string]any{}
	b, _ := json.Marshal(st)
	_ = json.Unmarshal(b, &out)
	out["notify_has_token"] = st.NotifyToken != ""
	out["notify_box_route"] = s.cfg.NotifyURL != "" && s.isOwner(ctx, u.ID)
	out["box_tz"] = s.cfg.Timezone
	out["home"] = s.homeOf(ctx, u)
	out["people"] = s.sandboxInfo(ctx, u) // own folder, sandbox (people.go)
	out["core"] = s.coreStatus()
	return out
}

func (s *Server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	st, err := s.store.GetSettings(ctx, u.ID)
	if err != nil {
		s.fail(w, err, "settings")
		return
	}
	var in struct {
		Title                *string                        `json:"title"`
		AppEffort            *string                        `json:"app_effort"`
		AppModel             *string                        `json:"app_model"`
		PhasesModel          *string                        `json:"phases_model"`
		PhasesEffort         *string                        `json:"phases_effort"`
		AppAccount           *int64                         `json:"app_account_id"`
		AppModels            map[string]string              `json:"app_models"`   // only the apps named change; "" = the default for all apps
		AppAccounts          map[string]int64               `json:"app_accounts"` // another engine's login for apps; -1 = its chat default
		DefaultProvider      *string                        `json:"default_provider"`
		DefaultCwd           *string                        `json:"default_cwd"`
		Claude               *store.AgentDefaults           `json:"claude"`
		Codex                *store.AgentDefaults           `json:"codex"`
		Agents               map[string]store.AgentDefaults `json:"agents"`
		SystemPrompt         *string                        `json:"system_prompt"`
		NotifyKind           *string                        `json:"notify_kind"`
		NotifyURL            *string                        `json:"notify_url"`
		NotifyToken          *string                        `json:"notify_token"`
		NotifyFinished       *bool                          `json:"notify_finished"`
		NotifyInput          *bool                          `json:"notify_input"`
		NotifyFailed         *bool                          `json:"notify_failed"`
		NotifyOnlyAway       *bool                          `json:"notify_only_away"`
		EnterSendNow         *bool                          `json:"enter_send_now"`
		EnterSends           *bool                          `json:"enter_sends"`
		ShowThinking         *bool                          `json:"show_thinking"`
		DeleteNoConfirm      *bool                          `json:"delete_no_confirm"`
		SidebarArchiveButton *bool                          `json:"sidebar_archive_button"`
		ArchiveDeleteDays    *int                           `json:"archive_delete_days"`
		InactiveDeleteDays   *int                           `json:"inactive_delete_days"`
		UsageWidget          *bool                          `json:"usage_widget"`
		WorktreeAutoCleanup  *bool                          `json:"worktree_auto_cleanup"`
		WorktreeIdleDays     *int                           `json:"worktree_idle_days"`
		ThreadTabs           *bool                          `json:"thread_tabs"`
		TabCloseAction       *string                        `json:"tab_close_action"`
		UsagePinned          *[]string                      `json:"usage_pinned"`
		Sidebar              *[]string                      `json:"sidebar"`
		Shortcuts            *map[string]string             `json:"shortcuts"`
		UsageNames           *map[string]string             `json:"usage_names"`
		UsageLinks           *map[string]string             `json:"usage_links"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if in.Title != nil && u.Role == "admin" && strings.TrimSpace(*in.Title) != "" {
		box, _ := s.store.GetSettings(ctx, 0)
		box.Title = strings.TrimSpace(*in.Title)
		_ = s.store.SaveBoxSettings(ctx, box)
		st.Title = box.Title
	}
	if in.DefaultProvider != nil && agent.KnownProvider(*in.DefaultProvider) {
		st.DefaultProvider = *in.DefaultProvider
	}
	if in.DefaultCwd != nil {
		p := strings.TrimSpace(*in.DefaultCwd)
		if p != "" {
			clean, err := s.checkDir(ctx, p)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			p = clean
		}
		st.DefaultCwd = p
	}
	if in.Claude != nil {
		st.Claude = *in.Claude
	}
	if in.Codex != nil {
		st.Codex = *in.Codex
	}
	for id, d := range in.Agents {
		if ag, ok := agent.ACPAgentByID(id); ok {
			if !ag.Logins || s.checkAccount(ctx, u, id, d.Account) != nil {
				d.Account = 0 // its own sign-in (or a login that is gone)
			}
			st.SetFor(id, d)
		}
	}
	if in.PhasesModel != nil {
		m := strings.TrimSpace(*in.PhasesModel)
		if p, _ := splitEngineModel(m); (m != "" && !core.ValidInferenceModel(m)) || p != "claude" {
			writeErr(w, http.StatusBadRequest, "Unknown model")
			return
		}
		st.PhasesModel = m
	}
	if in.PhasesEffort != nil {
		switch *in.PhasesEffort {
		case "", "low", "medium", "high", "xhigh", "max":
			st.PhasesEffort = *in.PhasesEffort
		default:
			writeErr(w, http.StatusBadRequest, "Unknown effort level")
			return
		}
	}
	if in.AppModel != nil {
		if !core.ValidInferenceModel(*in.AppModel) {
			writeErr(w, 400, "invalid app default model")
			return
		}
		if p, _ := splitEngineModel(*in.AppModel); !appEngineAllowed(p) {
			writeErr(w, 400, engineName(p)+" cannot be used for connected apps")
			return
		}
		st.AppModel = *in.AppModel
	}
	if in.AppEffort != nil {
		switch *in.AppEffort {
		case "", "low", "medium", "high", "xhigh", "max":
		default:
			writeErr(w, 400, "invalid app effort level")
			return
		}
		st.AppEffort = *in.AppEffort
	}
	if in.AppAccount != nil {
		if *in.AppAccount < -1 {
			writeErr(w, 400, "that account is not available")
			return
		}
		if *in.AppAccount >= 0 {
			if err := s.checkAccount(ctx, u, "claude", *in.AppAccount); err != nil {
				writeErr(w, 400, err.Error())
				return
			}
		}
		st.AppAccount = *in.AppAccount
	}
	// Switching only the account must work even when that login cannot list
	// models yet (e.g. not signed in); a model it does not offer falls back
	// to following the Claude default.
	accountOnly := in.AppAccount != nil && in.AppModel == nil && in.AppEffort == nil
	if (in.AppModel != nil && st.AppModel != "") || ((in.AppModel != nil || in.AppEffort != nil) && st.AppEffort != "") || (accountOnly && (st.AppModel != "" || st.AppEffort != "")) {
		models, err := s.personalInferenceModels(ctx, u, st)
		if err != nil && !accountOnly {
			writeErr(w, 503, "Could not load the models; try again shortly")
			return
		}
		var selected *inferenceModel
		for i := range models {
			if models[i].ID == appDefaultModel(st) {
				selected = &models[i]
				break
			}
		}
		if selected == nil && accountOnly && err == nil && st.AppModel != "" {
			st.AppModel = ""
			for i := range models {
				if models[i].ID == appDefaultModel(st) {
					selected = &models[i]
					break
				}
			}
		}
		if selected == nil && !accountOnly {
			writeErr(w, 400, "Choose a model Pocket AI offers")
			return
		}
		// selected is nil only for an account switch whose catalog could not
		// load: keep the saved choices, app requests report the problem.
		if selected != nil && st.AppEffort != "" && !supportsEffort(selected.efforts, st.AppEffort) {
			if in.AppEffort != nil && *in.AppEffort != "" {
				writeErr(w, 400, "This model does not support that effort level")
				return
			}
			// A model change must not leave an incompatible default behind.
			st.AppEffort = ""
		}
	}
	for provider, id := range in.AppAccounts {
		if provider == "claude" || !agent.KnownProvider(provider) || !appEngineAllowed(provider) || id < -1 {
			writeErr(w, 400, "that account is not available")
			return
		}
		if st.AppAccounts == nil {
			st.AppAccounts = map[string]int64{}
		}
		if id == -1 {
			delete(st.AppAccounts, provider)
			continue
		}
		if err := s.checkAccount(ctx, u, provider, id); err != nil {
			writeErr(w, 400, err.Error())
			return
		}
		st.AppAccounts[provider] = id
	}
	if len(in.AppModels) > 0 {
		if st.AppModels == nil {
			st.AppModels = map[string]string{}
		}
		var check []string
		for slug, model := range in.AppModels {
			model = strings.TrimSpace(model)
			if !validAppSlug(slug) || (model != "" && !core.ValidInferenceModel(model)) {
				writeErr(w, 400, "invalid app or model")
				return
			}
			if model != "" {
				if p, _ := splitEngineModel(model); !appEngineAllowed(p) {
					writeErr(w, 400, engineName(p)+" cannot be used for connected apps")
					return
				}
			}
			if model == "" {
				delete(st.AppModels, slug)
				continue
			}
			st.AppModels[slug] = model
			check = append(check, model)
		}
		if len(check) > 0 {
			models, err := s.personalInferenceModels(ctx, u, st)
			if err != nil {
				writeErr(w, 503, "Could not load the models; try again shortly")
				return
			}
			for _, m := range check {
				if !slices.ContainsFunc(models, func(x inferenceModel) bool { return x.ID == m }) {
					writeErr(w, 400, "Choose a model Pocket AI offers")
					return
				}
			}
		}
	}
	if in.SystemPrompt != nil {
		st.SystemPrompt = strings.TrimSpace(*in.SystemPrompt)
	}
	if in.NotifyKind != nil {
		switch *in.NotifyKind {
		case "apprise", "ntfy", "webhook":
			st.NotifyKind = *in.NotifyKind
		}
	}
	if in.UsagePinned != nil {
		st.UsagePinned = []string{}
		for _, k := range *in.UsagePinned {
			if k = strings.TrimSpace(k); k != "" && !strings.Contains(k, ",") && len(k) < 100 && len(st.UsagePinned) < 30 {
				st.UsagePinned = append(st.UsagePinned, k)
			}
		}
	}
	if in.Sidebar != nil {
		st.Sidebar = []string{}
		for _, id := range *in.Sidebar {
			if sidebarID.MatchString(id) && len(st.Sidebar) < 60 {
				st.Sidebar = append(st.Sidebar, id)
			}
		}
	}
	if in.Shortcuts != nil {
		st.Shortcuts = map[string]string{}
		for id, keys := range *in.Shortcuts {
			if shortcutID.MatchString(id) && len(keys) <= 40 && len(st.Shortcuts) < 40 {
				st.Shortcuts[id] = strings.ToLower(strings.TrimSpace(keys))
			}
		}
	}
	if in.UsageNames != nil {
		st.UsageNames = map[string]string{}
		for g, n := range *in.UsageNames {
			if n = strings.TrimSpace(n); usageKey.MatchString(g) && n != "" && len(n) <= 60 && len(st.UsageNames) < 50 {
				st.UsageNames[g] = n
			}
		}
	}
	if in.UsageLinks != nil {
		st.UsageLinks = map[string]string{}
		for k, g := range *in.UsageLinks {
			if usageKey.MatchString(k) && usageKey.MatchString(g) && len(st.UsageLinks) < 50 {
				st.UsageLinks[k] = g
			}
		}
	}
	if in.NotifyURL != nil {
		st.NotifyURL = strings.TrimSpace(*in.NotifyURL)
	}
	if in.WorktreeIdleDays != nil {
		if *in.WorktreeIdleDays < 0 || *in.WorktreeIdleDays > 365 {
			writeErr(w, http.StatusBadRequest, "worktree_idle_days must be 0 (never) to 365")
			return
		}
		st.WorktreeIdleDays = *in.WorktreeIdleDays
	}
	if in.ArchiveDeleteDays != nil {
		if *in.ArchiveDeleteDays < 0 || *in.ArchiveDeleteDays > 3650 {
			writeErr(w, http.StatusBadRequest, "archive_delete_days must be 0 (never) to 3650")
			return
		}
		st.ArchiveDeleteDays = *in.ArchiveDeleteDays
	}
	if in.InactiveDeleteDays != nil {
		if *in.InactiveDeleteDays < 0 || *in.InactiveDeleteDays > 3650 {
			writeErr(w, http.StatusBadRequest, "inactive_delete_days must be 0 (never) to 3650")
			return
		}
		st.InactiveDeleteDays = *in.InactiveDeleteDays
	}
	if in.TabCloseAction != nil {
		switch *in.TabCloseAction {
		case "", "keep":
			st.TabCloseAction = "keep"
		case "stop", "archive":
			st.TabCloseAction = *in.TabCloseAction
		default:
			writeErr(w, http.StatusBadRequest, "tab_close_action must be keep, stop, or archive")
			return
		}
	}
	for _, b := range []struct {
		in  *bool
		out *bool
	}{{in.NotifyFinished, &st.NotifyFinished}, {in.NotifyInput, &st.NotifyInput}, {in.NotifyFailed, &st.NotifyFailed},
		{in.NotifyOnlyAway, &st.NotifyOnlyAway}, {in.EnterSends, &st.EnterSends}, {in.EnterSendNow, &st.EnterSendNow}, {in.ShowThinking, &st.ShowThinking}, {in.DeleteNoConfirm, &st.DeleteNoConfirm}, {in.SidebarArchiveButton, &st.SidebarArchiveButton},
		{in.WorktreeAutoCleanup, &st.WorktreeAutoCleanup}, {in.UsageWidget, &st.UsageWidget}, {in.ThreadTabs, &st.ThreadTabs}} {
		if b.in != nil {
			*b.out = *b.in
		}
	}
	if err := s.store.SaveSettings(ctx, u.ID, st); err != nil {
		s.fail(w, err, "save settings")
		return
	}
	if in.NotifyToken != nil {
		_ = s.store.SetUserSetting(ctx, u.ID, "notify_token", strings.TrimSpace(*in.NotifyToken))
	}
	if ((in.WorktreeAutoCleanup != nil && *in.WorktreeAutoCleanup) || (in.WorktreeIdleDays != nil && *in.WorktreeIdleDays > 0)) && u.MayRun() {
		base := s.rt.ctx // the server's lifetime, not this request's
		if base == nil {
			base = context.Background()
		}
		go s.autoCleanupUser(base, u.ID)
	}
	if in.ArchiveDeleteDays != nil && *in.ArchiveDeleteDays > 0 {
		base := s.rt.ctx
		if base == nil {
			base = context.Background()
		}
		go s.deleteOldArchived(base, u.ID) // right away, not an hour later
	}
	if in.InactiveDeleteDays != nil && *in.InactiveDeleteDays > 0 {
		base := s.rt.ctx
		if base == nil {
			base = context.Background()
		}
		go s.deleteOldInactive(base, u.ID) // right away, not an hour later
	}
	s.touch()
	st, _ = s.store.GetSettings(ctx, u.ID)
	writeJSON(w, http.StatusOK, s.publicSettings(ctx, u, st))
}

// notifyRoute is where a person's notifications go: their own route, else
// (for the owner) the box route from the environment.
func (s *Server) notifyRoute(ctx context.Context, uid int64, st store.Settings) (kind, url, token string) {
	if st.NotifyURL != "" {
		return st.NotifyKind, st.NotifyURL, st.NotifyToken
	}
	if s.cfg.NotifyURL != "" && s.isOwner(ctx, uid) {
		return s.cfg.NotifyKind, s.cfg.NotifyURL, ""
	}
	return "", "", ""
}

// notifyUser sends one message to a person.
func (s *Server) notifyUser(ctx context.Context, uid int64, what, title, body, link string) {
	st, err := s.store.GetSettings(ctx, uid)
	if err != nil {
		return
	}
	kind, url, token := s.notifyRoute(ctx, uid, st)
	if url == "" {
		return
	}
	go func() {
		c, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if err := notify.Send(c, kind, url, token, title, body, link); err != nil {
			s.log.Warn("notification failed", "user", uid, "what", what, "err", err)
		}
	}()
}

func (s *Server) handleTestNotify(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	st, _ := s.store.GetSettings(ctx, u.ID)
	kind, url, token := s.notifyRoute(ctx, u.ID, st)
	if url == "" {
		writeErr(w, http.StatusBadRequest, "set a notification address first")
		return
	}
	if err := notify.Send(ctx, kind, url, token, "Pocket AI", "Notifications work. Finished turns and questions from your agents will look like this.", s.cfg.BaseURL); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSystemInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	info := map[string]any{
		"version": Version, "go": runtime.Version(), "uptime": time.Since(s.started).Round(time.Second).String(),
		"counts": s.store.UserCounts(ctx, u.ID), "core": s.coreStatus(), "auth_mode": s.cfg.AuthMode,
		"base_url": s.cfg.BaseURL, "timezone": s.cfg.Timezone,
	}
	if u.MayRun() {
		info["roots"] = s.pickerRoots(ctx, u)
		info["people"] = s.sandboxInfo(ctx, u)
		info["claude_bin"], info["codex_bin"] = s.cfg.ClaudeBin, s.cfg.CodexBin
		info["live"] = s.rt.liveCount()
		info["providers"] = s.providersFor(ctx, u, false)
	}
	if u.Role == "admin" {
		if fi, err := os.Stat(s.cfg.DBPath); err == nil {
			info["db_size"] = fi.Size()
		}
		info["users"], _ = s.store.CountUsers(ctx)
	}
	writeJSON(w, http.StatusOK, info)
}

// handleBackup streams a consistent copy of the whole database; only an
// admin, and only while they are the only person on the box.
func (s *Server) handleBackup(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(ctx)
	if u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "only an admin can download the database")
		return
	}
	if n, _ := s.store.CountUsers(ctx); n > 1 {
		writeErr(w, http.StatusForbidden, "the database holds other people's conversations; back it up on the server (pocket-ai backup)")
		return
	}
	tmp := fmt.Sprintf("%s/backups/download-%d.db", s.cfg.DataDir, time.Now().UnixNano())
	if err := s.store.Backup(ctx, tmp); err != nil {
		s.fail(w, err, "backup")
		return
	}
	defer os.Remove(tmp)
	w.Header().Set("Content-Type", "application/vnd.sqlite3")
	w.Header().Set("Content-Disposition", `attachment; filename="pocket-ai-`+time.Now().Format("20060102")+`.db"`)
	http.ServeFile(w, r, tmp)
}

// shortcutID is a keyboard shortcut action id ("reopen_tab").
var shortcutID = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// usageKey: a limits key ("claude", "claude:3", "claude@2+claude-max") or an account group id.
var usageKey = regexp.MustCompile(`^[a-z][a-z0-9:@+._-]{0,79}$`)

// a sidebar menu item ("files"), or "-files" when the person removed it
var sidebarID = regexp.MustCompile(`^-?[a-z][a-z0-9_]{0,31}$`)
