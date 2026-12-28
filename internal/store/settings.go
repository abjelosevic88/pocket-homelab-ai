package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
)

// DefaultTitle is the app title until someone changes it.
const DefaultTitle = "Pocket AI"

// AgentDefaults are a person's defaults for one provider.
type AgentDefaults struct {
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Mode   string `json:"mode"`
	Speed  string `json:"speed"`
	// Account is the login new threads use (0 = the server's own).
	Account int64 `json:"account_id"`
}

// Settings are the box settings plus one person's preferences.
type Settings struct {
	Title         string `json:"title"`
	SetupComplete bool   `json:"setup_complete"`

	AppEffort  string `json:"app_effort"`     // empty uses medium when supported
	AppModel   string `json:"app_model"`      // empty follows Claude defaults
	AppAccount int64  `json:"app_account_id"` // Claude login for apps; -1 follows Claude defaults
	// AppModels: a default model for one connected app (Core app slug →
	// model id, "codex/gpt-5.5" for another engine); missing = AppModel.
	AppModels map[string]string `json:"app_models"`
	// AppAccounts: the login apps use for another engine's models (provider
	// → account id); missing = the one new chats with it use. Claude's is
	// AppAccount.
	AppAccounts map[string]int64 `json:"app_accounts"`
	// AppSeen: the apps that asked Pocket AI for text (slug → name), so
	// Settings can offer a default for each.
	AppSeen map[string]string `json:"app_seen"`
	// PhasesModel is the Claude model that reads a plan's phases (empty = sonnet).
	PhasesModel string `json:"phases_model"`
	// PhasesEffort is its effort level (empty = medium, when the model has levels).
	PhasesEffort    string        `json:"phases_effort"`
	DefaultProvider string        `json:"default_provider"` // claude | codex
	DefaultCwd      string        `json:"default_cwd"`
	Claude          AgentDefaults `json:"claude"`
	Codex           AgentDefaults `json:"codex"`
	// Agents: the defaults for the ACP agents (Gemini CLI, OpenCode, …), by id.
	Agents       map[string]AgentDefaults `json:"agents"`
	SystemPrompt string                   `json:"system_prompt"`

	NotifyKind     string `json:"notify_kind"` // apprise | ntfy | webhook
	NotifyURL      string `json:"notify_url"`
	NotifyToken    string `json:"-"`
	NotifyFinished bool   `json:"notify_finished"`
	NotifyInput    bool   `json:"notify_input"`
	NotifyFailed   bool   `json:"notify_failed"`
	NotifyOnlyAway bool   `json:"notify_only_away"`

	EnterSends   bool `json:"enter_sends"`
	EnterSendNow bool `json:"enter_send_now"`
	ShowThinking bool `json:"show_thinking"`
	// Delete a conversation from its menu at once, without "Delete this thread?".
	DeleteNoConfirm bool `json:"delete_no_confirm"`
	// Show a quick Archive button on each conversation in the sidebar (off by default).
	SidebarArchiveButton bool `json:"sidebar_archive_button"`
	// Archived conversations are deleted this many days after they went to
	// the archive (favorites kept); 0 = never, the default.
	ArchiveDeleteDays int `json:"archive_delete_days"`
	// Unarchived conversations with no activity for this many days are
	// deleted automatically (favorites, running agents, Remote Control,
	// heartbeats and waiting prompts are kept); 0 = never, the default.
	InactiveDeleteDays int `json:"inactive_delete_days"`

	// The plan-limit panel in the sidebar, and which limits it shows
	// ("provider:window id"; empty = all of them).
	UsageWidget bool     `json:"usage_widget"`
	UsagePinned []string `json:"usage_pinned"`

	// Open threads as tabs along the top (the tabs themselves live in the
	// browser), and what closing a tab does: keep | stop | archive.
	ThreadTabs          bool   `json:"thread_tabs"`
	TabCloseAction      string `json:"tab_close_action"`
	WorktreeAutoCleanup bool   `json:"worktree_auto_cleanup"`
	// Archive worktrees with no prompts, commits or file changes for this
	// many days (branch and uncommitted work kept); 0 = never.
	WorktreeIdleDays int `json:"worktree_idle_days"`

	// The sidebar menu: item ids in the person's order, "-id" = removed.
	// Empty = the default menu; ids missing here keep their default place.
	Sidebar []string `json:"sidebar"`

	// Keyboard shortcuts changed from their defaults: action id → keys
	// ("mod+shift+t"; "" = turned off). The defaults live in the web app.
	Shortcuts map[string]string `json:"shortcuts"`

	// Usage → Plan limits: the person's own names for their accounts
	// (account group id → name), and logins that cannot tell who they are
	// (a token login) put with an account by hand (limits key → group id).
	UsageNames map[string]string `json:"usage_names"`
	UsageLinks map[string]string `json:"usage_links"`
}

func defaults() Settings {
	return Settings{
		Title: DefaultTitle, DefaultProvider: "claude", AppAccount: -1,
		Claude:     AgentDefaults{Model: "default", Effort: "high", Mode: "default"},
		Codex:      AgentDefaults{Model: "", Effort: "high", Mode: "on-request"},
		NotifyKind: "apprise", NotifyFinished: true, NotifyInput: true, NotifyFailed: true, NotifyOnlyAway: true,
		EnterSends:     true,
		UsageWidget:    true,
		ThreadTabs:     true,
		TabCloseAction: "keep",
		Sidebar:        []string{},
		Shortcuts:      map[string]string{},
		UsageNames:     map[string]string{},
		UsageLinks:     map[string]string{},
		Agents:         map[string]AgentDefaults{},
		AppModels:      map[string]string{},
		AppSeen:        map[string]string{},
		AppAccounts:    map[string]int64{},
	}
}

// For is the person's defaults for one provider.
func (st Settings) For(provider string) AgentDefaults {
	switch provider {
	case "claude":
		return st.Claude
	case "codex":
		return st.Codex
	}
	return st.Agents[provider]
}

// SetFor stores the person's defaults for one provider.
func (st *Settings) SetFor(provider string, d AgentDefaults) {
	switch provider {
	case "claude":
		st.Claude = d
	case "codex":
		st.Codex = d
	default:
		if st.Agents == nil {
			st.Agents = map[string]AgentDefaults{}
		}
		st.Agents[provider] = d
	}
}

// GetSettings loads the box settings plus the preferences of userID, with
// defaults applied. userID 0 gives the box settings with default preferences.
func (s *Store) GetSettings(ctx context.Context, userID int64) (Settings, error) {
	st := defaults()
	rows, err := s.DB.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN ('title', 'setup_complete')
		UNION ALL SELECT key, value FROM user_settings WHERE user_id = ?`, userID)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return st, err
		}
		switch k {
		case "title":
			if v != "" {
				st.Title = v
			}
		case "setup_complete":
			st.SetupComplete = v == "1"
		case "app_effort":
			st.AppEffort = v
		case "app_model":
			st.AppModel = v
		case "phases_model":
			st.PhasesModel = v
		case "phases_effort":
			st.PhasesEffort = v
		case "app_account":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				st.AppAccount = n
			}
		case "default_provider":
			st.DefaultProvider = v
		case "default_cwd":
			st.DefaultCwd = v
		case "claude.model":
			st.Claude.Model = v
		case "claude.effort":
			st.Claude.Effort = v
		case "claude.mode":
			st.Claude.Mode = v
		case "claude.speed":
			st.Claude.Speed = v
		case "codex.speed":
			st.Codex.Speed = v
		case "claude.account":
			st.Claude.Account, _ = strconv.ParseInt(v, 10, 64)
		case "codex.account":
			st.Codex.Account, _ = strconv.ParseInt(v, 10, 64)
		case "codex.model":
			st.Codex.Model = v
		case "codex.effort":
			st.Codex.Effort = v
		case "codex.mode":
			st.Codex.Mode = v
		case "system_prompt":
			st.SystemPrompt = v
		case "notify_kind":
			st.NotifyKind = v
		case "notify_url":
			st.NotifyURL = v
		case "notify_token":
			st.NotifyToken = v
		case "notify_finished":
			st.NotifyFinished = v != "0"
		case "notify_input":
			st.NotifyInput = v != "0"
		case "notify_failed":
			st.NotifyFailed = v != "0"
		case "notify_only_away":
			st.NotifyOnlyAway = v != "0"
		case "enter_send_now":
			st.EnterSendNow = v == "1"
		case "enter_sends":
			st.EnterSends = v != "0"
		case "show_thinking":
			st.ShowThinking = v == "1"
		case "delete_no_confirm":
			st.DeleteNoConfirm = v == "1"
		case "sidebar_archive_button":
			st.SidebarArchiveButton = v == "1"
		case "archive_delete_days":
			st.ArchiveDeleteDays, _ = strconv.Atoi(v)
		case "inactive_delete_days":
			st.InactiveDeleteDays, _ = strconv.Atoi(v)
		case "usage_widget":
			st.UsageWidget = v != "0"
		case "worktree_auto_cleanup":
			st.WorktreeAutoCleanup = v == "1"
		case "worktree_idle_days":
			st.WorktreeIdleDays, _ = strconv.Atoi(v)
		case "thread_tabs":
			st.ThreadTabs = v != "0"
		case "tab_close_action":
			if v == "keep" || v == "stop" || v == "archive" {
				st.TabCloseAction = v
			}
		case "usage_pinned":
			st.UsagePinned = splitList(v)
		case "sidebar":
			st.Sidebar = splitList(v)
		case "shortcuts":
			_ = json.Unmarshal([]byte(v), &st.Shortcuts)
		case "usage_names":
			_ = json.Unmarshal([]byte(v), &st.UsageNames)
		case "usage_links":
			_ = json.Unmarshal([]byte(v), &st.UsageLinks)
		case "app_models":
			_ = json.Unmarshal([]byte(v), &st.AppModels)
		case "app_seen":
			_ = json.Unmarshal([]byte(v), &st.AppSeen)
		case "app_accounts":
			_ = json.Unmarshal([]byte(v), &st.AppAccounts)
		default:
			if id, field, ok := acpKey(k); ok {
				d := st.Agents[id]
				switch field {
				case "model":
					d.Model = v
				case "effort":
					d.Effort = v
				case "mode":
					d.Mode = v
				case "speed":
					d.Speed = v
				case "account":
					d.Account, _ = strconv.ParseInt(v, 10, 64)
				}
				st.Agents[id] = d
			}
		}
	}
	return st, rows.Err()
}

func b2s(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// SaveSettings stores a person's preferences (not the notify token).
func (s *Store) SaveSettings(ctx context.Context, userID int64, st Settings) error {
	kv := map[string]string{
		"app_effort": st.AppEffort, "app_model": st.AppModel, "phases_model": st.PhasesModel, "phases_effort": st.PhasesEffort, "app_account": strconv.FormatInt(st.AppAccount, 10), "default_provider": st.DefaultProvider, "default_cwd": st.DefaultCwd,
		"claude.model": st.Claude.Model, "claude.effort": st.Claude.Effort, "claude.mode": st.Claude.Mode,
		"codex.model": st.Codex.Model, "codex.effort": st.Codex.Effort, "codex.mode": st.Codex.Mode,
		"claude.speed": st.Claude.Speed, "codex.speed": st.Codex.Speed,
		"claude.account": strconv.FormatInt(st.Claude.Account, 10), "codex.account": strconv.FormatInt(st.Codex.Account, 10),
		"system_prompt": st.SystemPrompt,
		"notify_kind":   st.NotifyKind, "notify_url": st.NotifyURL, "notify_finished": b2s(st.NotifyFinished),
		"notify_input": b2s(st.NotifyInput), "notify_failed": b2s(st.NotifyFailed), "notify_only_away": b2s(st.NotifyOnlyAway),
		"enter_send_now": b2s(st.EnterSendNow), "enter_sends": b2s(st.EnterSends), "show_thinking": b2s(st.ShowThinking),
		"delete_no_confirm": b2s(st.DeleteNoConfirm), "sidebar_archive_button": b2s(st.SidebarArchiveButton), "archive_delete_days": strconv.Itoa(st.ArchiveDeleteDays),
		"inactive_delete_days": strconv.Itoa(st.InactiveDeleteDays), "tab_close_action": st.TabCloseAction,
		"usage_widget": b2s(st.UsageWidget), "thread_tabs": b2s(st.ThreadTabs), "usage_pinned": strings.Join(st.UsagePinned, ","),
		"worktree_auto_cleanup": b2s(st.WorktreeAutoCleanup),
		"worktree_idle_days":    strconv.Itoa(st.WorktreeIdleDays),
		"sidebar":               strings.Join(st.Sidebar, ","),
		"shortcuts":             shortcutsJSON(st.Shortcuts),
		"usage_names":           shortcutsJSON(st.UsageNames),
		"usage_links":           shortcutsJSON(st.UsageLinks),
		"app_models":            shortcutsJSON(st.AppModels),
		"app_accounts":          accountsJSON(st.AppAccounts),
	}
	for id, d := range st.Agents {
		if !validAgentID(id) {
			continue
		}
		kv["acp."+id+".model"], kv["acp."+id+".effort"], kv["acp."+id+".mode"] = d.Model, d.Effort, d.Mode
		kv["acp."+id+".speed"], kv["acp."+id+".account"] = d.Speed, strconv.FormatInt(d.Account, 10)
	}
	return s.putUserSettings(ctx, userID, kv)
}

// NoteInferenceApp remembers an app that asked for text (Settings → App
// defaults lists it). Only this key is written, so a settings save at the
// same moment is not undone.
func (s *Store) NoteInferenceApp(ctx context.Context, userID int64, seen map[string]string, slug, name string) error {
	next := map[string]string{}
	for k, v := range seen {
		next[k] = v
	}
	next[slug] = name
	return s.putUserSettings(ctx, userID, map[string]string{"app_seen": shortcutsJSON(next)})
}

// acpKey splits "acp.<id>.<field>".
func acpKey(k string) (id, field string, ok bool) {
	rest, found := strings.CutPrefix(k, "acp.")
	if !found {
		return "", "", false
	}
	i := strings.LastIndexByte(rest, '.')
	if i <= 0 || !validAgentID(rest[:i]) {
		return "", "", false
	}
	return rest[:i], rest[i+1:], true
}

func validAgentID(id string) bool {
	if id == "" || len(id) > 40 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// ACPEnv is what an ACP agent is given in its environment (API keys, an
// endpoint), set by an admin for the whole box.
func (s *Store) ACPEnv(ctx context.Context, id string) map[string]string {
	out := map[string]string{}
	_ = json.Unmarshal([]byte(s.BoxSetting(ctx, "acp_env."+id)), &out)
	return out
}

// SetACPEnv replaces an ACP agent's environment.
func (s *Store) SetACPEnv(ctx context.Context, id string, env map[string]string) error {
	if !validAgentID(id) {
		return ErrNotFound
	}
	b, _ := json.Marshal(env)
	return s.SetBoxSetting(ctx, "acp_env."+id, string(b))
}

func shortcutsJSON(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func accountsJSON(m map[string]int64) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func splitList(v string) []string {
	out := []string{}
	for _, x := range strings.Split(v, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// UserSetting reads one raw key of a person's settings ("" when missing).
func (s *Store) UserSetting(ctx context.Context, userID int64, key string) string {
	var v string
	_ = s.DB.QueryRowContext(ctx, `SELECT value FROM user_settings WHERE user_id = ? AND key = ?`, userID, key).Scan(&v)
	return v
}

// SetUserSetting stores one key for a person.
func (s *Store) SetUserSetting(ctx context.Context, userID int64, key, value string) error {
	return s.putUserSettings(ctx, userID, map[string]string{key: value})
}

// SaveBoxSettings stores the settings of the box itself: title and setup state.
func (s *Store) SaveBoxSettings(ctx context.Context, st Settings) error {
	kv := map[string]string{"title": st.Title, "setup_complete": b2s(st.SetupComplete)}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for k, v := range kv {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) putUserSettings(ctx context.Context, userID int64, kv map[string]string) error {
	if userID <= 0 {
		return ErrNotFound
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck
	for k, v := range kv {
		if _, err := tx.ExecContext(ctx, `INSERT INTO user_settings (user_id, key, value) VALUES (?, ?, ?)
			ON CONFLICT(user_id, key) DO UPDATE SET value = excluded.value`, userID, k, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// OwnerID is the account the box was set up with (the first user): keys
// given to the whole box through the environment are theirs.
func (s *Store) OwnerID(ctx context.Context) int64 {
	var id sql.NullInt64
	_ = s.DB.QueryRowContext(ctx, `SELECT MIN(id) FROM users`).Scan(&id)
	return id.Int64
}

// UserIDs lists every user id.
func (s *Store) UserIDs(ctx context.Context) []int64 {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM users ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// BoxSetting reads one box-wide key ("" when missing).
func (s *Store) BoxSetting(ctx context.Context, key string) string {
	var v string
	_ = s.DB.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	return v
}

// SetBoxSetting stores one box-wide key.
func (s *Store) SetBoxSetting(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
