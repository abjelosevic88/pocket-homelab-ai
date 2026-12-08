package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
	"github.com/go-chi/chi/v5"
)

func (s *Server) useWorktree(id int64) func() {
	if id <= 0 {
		return func() {}
	}
	mu := &s.wtUseMu[uint64(id)%uint64(len(s.wtUseMu))]
	mu.RLock()
	return mu.RUnlock
}

// Sends and terminal starts use the same gate, including conversations
// opened in a worktree folder without an explicit worktree_id.
func (s *Server) useWorktreeFolder(ctx context.Context, hostID, id int64, folder string) (func(), error) {
	if id == 0 {
		wt, err := s.store.WorktreeForFolder(ctx, hostID, path.Clean(folder))
		if errors.Is(err, store.ErrNotFound) {
			return func() {}, nil
		}
		if err != nil {
			return func() {}, err
		}
		id = wt.ID
	}
	unlock := s.useWorktree(id)
	wt, err := s.store.GetWorktreeAny(ctx, id)
	if err == nil && wt.Status != "active" {
		err = errConflict("This worktree is archived; restore it from Worktrees to continue")
	}
	if err != nil {
		unlock()
		return func() {}, err
	}
	return unlock, nil
}

func (s *Server) lockWorktreeRequest(r *http.Request) func() {
	id, _ := strconv.ParseUint(chi.URLParam(r, "id"), 10, 64)
	mu := &s.wtUseMu[id%uint64(len(s.wtUseMu))]
	mu.Lock()
	return mu.Unlock
}

type cleanupItem struct {
	ID     int64  `json:"id"`
	Branch string `json:"branch"`
	Status string `json:"status"` // ready | archived | skipped
	Reason string `json:"reason"`
	// ReasonCode is Reason as a stable key to group by (one of the
	// reason* constants): for ready and archived worktrees the rule that
	// applies (merged: folder and branch deleted; idle: archived, branch
	// kept), for skipped ones why it was left. Empty in results saved
	// before 0.151.0.
	ReasonCode string `json:"reason_code,omitempty"`
	// LastActive: when the idle check last saw activity (RFC 3339), when it ran.
	LastActive string `json:"last_active,omitempty"`
}
type cleanupResult struct {
	Archived  []string      `json:"archived"`
	Skipped   []string      `json:"skipped"`
	Items     []cleanupItem `json:"items"`
	CheckedAt string        `json:"checked_at"`
	// IdleDays is the idle limit the pass used; 0: it did not check for idle worktrees.
	IdleDays int `json:"idle_days,omitempty"`
}

// cleanupItem.ReasonCode values.
const (
	reasonMerged         = "merged"          // ready/archived: merged; folder and branch deleted
	reasonIdle           = "idle"            // ready/archived: idle; archived, branch and work kept
	reasonNotMerged      = "not_merged"      // commits not confirmed merged
	reasonRecentlyActive = "recently_active" // activity within the idle limit
	reasonAgentWorking   = "agent_working"   // an agent is working or has queued messages
	reasonTerminalOpen   = "terminal_open"   // a terminal is open in the folder
	reasonInUse          = "in_use"          // in use right now (a send, setup running)
	reasonLocalChanges   = "local_changes"   // uncommitted files block merged cleanup
	reasonNeedsReview    = "needs_review"    // locked, Git operation, base branch, custom teardown, …
	reasonUnavailable    = "unavailable"     // machine, folder or repository gone or not allowed
	reasonChanged        = "changed"         // something changed during removal; stopped
	reasonCheckFailed    = "check_failed"    // could not check (error, timeout)
)

// scriptReasonCode classifies a reason the cleanup shell scripts print.
func scriptReasonCode(reason string) string {
	switch reason {
	case "Uncommitted or untracked files":
		return reasonLocalChanges
	case "Worktree folder is missing", "Main repository is missing", "Base branch is missing":
		return reasonUnavailable
	}
	if strings.HasPrefix(reason, "Could not") {
		return reasonCheckFailed
	}
	return reasonNeedsReview
}

type cleanupInput struct {
	DeleteBranches bool    `json:"delete_branches"`
	Preview        bool    `json:"preview"`
	IDs            []int64 `json:"ids"` // nil = all; [] = none
	// IdleDays > 0 also archives worktrees nothing happened in for that
	// long (no prompts, commits or file changes), merged or not, keeping
	// their branch and uncommitted work. IdleOnly skips the merge check.
	IdleDays int  `json:"idle_days"`
	IdleOnly bool `json:"idle_only"`
}

// A separate path from manual Archive: never force removal, run arbitrary
// teardown commands, or use a stale display badge as permission to delete.
func (s *Server) handleCleanupWorktrees(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	var in cleanupInput
	if err := decode(r, &in); err != nil {
		writeErr(w, 400, "invalid json")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 150*time.Second)
	defer cancel()
	result, err := s.cleanupWorktrees(ctx, me(r), in)
	if err != nil {
		s.fail(w, err, "clean up worktrees")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) cleanupWorktrees(ctx context.Context, uid int64, in cleanupInput) (cleanupResult, error) {
	result := cleanupResult{Archived: []string{}, Skipped: []string{}, Items: []cleanupItem{}, CheckedAt: store.Now(), IdleDays: max(in.IdleDays, 0)}
	if !s.wtCleanupMu.TryLock() {
		return result, errConflict("a worktree cleanup is already running; try again shortly")
	}
	defer s.wtCleanupMu.Unlock()
	list, err := s.store.ListWorktrees(ctx, uid, "active")
	if err != nil {
		return result, err
	}
	selected := map[int64]bool{}
	for _, id := range in.IDs {
		selected[id] = true
	}
	for _, wt := range list {
		if in.IDs != nil && !selected[wt.ID] {
			continue
		}
		item := cleanupItem{ID: wt.ID, Branch: wt.Branch, Status: "skipped", Reason: "Check timed out; try again", ReasonCode: reasonCheckFailed}
		if ctx.Err() == nil {
			item = s.cleanupOne(ctx, uid, wt.ID, in)
		}
		result.Items = append(result.Items, item)
		if item.Status == "archived" {
			result.Archived = append(result.Archived, item.Branch)
		}
		if item.Status == "skipped" {
			result.Skipped = append(result.Skipped, item.Branch)
		}
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if len(result.Archived) > 0 {
		s.publishWorktrees(uid)
	}
	// Retain the latest real result for background runs and page reloads.
	if !in.Preview {
		data, err := json.Marshal(result)
		if err == nil {
			err = s.store.SetUserSetting(saveCtx, uid, "worktree_cleanup_result", string(data))
		}
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

func (s *Server) cleanupOne(ctx context.Context, uid, id int64, in cleanupInput) cleanupItem {
	mu := &s.wtUseMu[uint64(id)%uint64(len(s.wtUseMu))]
	item := cleanupItem{ID: id, Status: "skipped"}
	if !mu.TryLock() {
		if wt, err := s.store.GetWorktree(ctx, uid, id); err == nil {
			item.Branch = wt.Branch
		}
		item.Reason, item.ReasonCode = "Worktree is in use; try again shortly", reasonInUse
		return item
	}
	defer mu.Unlock()
	wt, err := s.store.GetWorktree(ctx, uid, id)
	if err != nil {
		item.Reason, item.ReasonCode = "Worktree is no longer available", reasonUnavailable
		return item
	}
	item.Branch = wt.Branch
	if wt.Status != "active" {
		item.Reason, item.ReasonCode = "Already archived", reasonUnavailable
		return item
	}
	if wt.Setup == "running" {
		item.Reason, item.ReasonCode = "Setup is running", reasonInUse
		return item
	}
	if len(s.busyThreads(ctx, wt)) > 0 {
		item.Reason, item.ReasonCode = "An agent is working or has queued messages", reasonAgentWorking
		return item
	}
	// Holds and reattached processes are also work, even before their status
	// has caught up after a restart. Fail closed on a failed thread query.
	threads, err := s.store.WorktreeUse(ctx, wt.HostID, wt.Path, wt.ID)
	if err != nil {
		item.Reason, item.ReasonCode = "Could not check conversations", reasonCheckFailed
		return item
	}
	for _, t := range threads {
		s.rt.decorate(t)
		s.re.mu.Lock()
		pending := s.re.pending[t.ID] != nil
		s.re.mu.Unlock()
		runtimeBusy := false
		if run := s.rt.get(t.ID); run != nil {
			run.mu.Lock()
			runtimeBusy = run.working() || len(run.tasks) > 0 || len(run.pending) > 0 || run.linkDown || run.remote
			run.mu.Unlock()
		}
		if runtimeBusy || t.External || t.Reconnecting || pending || t.Status == "running" || t.Status == "waiting" || t.Queued > 0 || s.holds().held(t.ID) || s.isReattached(t.ID) {
			item.Reason, item.ReasonCode = "An agent is working or has queued messages", reasonAgentWorking
			return item
		}
	}
	s.terms.mu.Lock()
	for _, t := range s.terms.terms {
		t.mu.Lock()
		active := !t.ended && t.HostID == wt.HostID && (path.Clean(t.Cwd) == path.Clean(wt.Path) || strings.HasPrefix(path.Clean(t.Cwd), path.Clean(wt.Path)+"/"))
		t.mu.Unlock()
		if active {
			item.Reason, item.ReasonCode = "A terminal is open in this worktree", reasonTerminalOpen
			break
		}
	}
	s.terms.mu.Unlock()
	if item.Reason != "" {
		return item
	}
	h, err := s.host(ctx, wt.HostID)
	if err != nil {
		item.Reason, item.ReasonCode = "Machine is unavailable: "+err.Error(), reasonUnavailable
		return item
	}
	if (h != nil && !s.mayUseHost(ctx, uid, h)) || (h == nil && !s.ownFolder(ctx, uid, wt.Path)) {
		item.Reason, item.ReasonCode = "Access to this machine is no longer allowed", reasonUnavailable
		return item
	}
	// Custom teardown can mutate files or start background processes. Leave
	// those worktrees to the explicit Archive action, which runs their hooks.
	cfg := s.repoConfig(ctx, h, wt.HostID, wt.Repo).Effective
	if len(cfg.Teardown) > 0 {
		item.Reason, item.ReasonCode = "Custom teardown configured; use Archive from the worktree panel", reasonNeedsReview
		return item
	}
	if in.IdleOnly && in.IdleDays > 0 {
		return s.cleanupIdle(ctx, h, wt, threads, in, "", "")
	}
	merged, attempted := s.cleanupMerged(ctx, h, wt, threads, in)
	if merged.Status != "skipped" || attempted || in.IdleDays <= 0 {
		return merged
	}
	return s.cleanupIdle(ctx, h, wt, threads, in, merged.Reason, merged.ReasonCode)
}

// cleanupMerged removes a worktree whose current commits are merged, and its
// branch. attempted: removal began, so the folder may already be gone.
func (s *Server) cleanupMerged(ctx context.Context, h *store.Host, wt *store.Worktree, threads []*store.Thread, in cleanupInput) (item cleanupItem, attempted bool) {
	item = cleanupItem{ID: wt.ID, Branch: wt.Branch, Status: "skipped"}
	// Agents often switch to a branch of their own; judge the one checked out.
	out, stderr, err := shOn(ctx, h, 90*time.Second, wtCleanupInspect, wt.Path, wt.Repo, "", wt.Base, wt.BaseSHA, strconv.FormatInt(wt.ID, 10))
	if err != nil {
		item.Reason, item.ReasonCode = "Could not verify merge: "+scriptErr(stderr, err).Error(), reasonCheckFailed
		return item, false
	}
	m := kv(out)
	if m["reason"] != "" {
		item.Reason, item.ReasonCode = m["reason"], scriptReasonCode(m["reason"])
		return item, false
	}
	head, branch := m["head"], m["branch"]
	if head == "" || branch == "" {
		item.Reason, item.ReasonCode = "Could not verify the current commit", reasonCheckFailed
		return item, false
	}
	item.Branch = branch
	merged := m["merged"] == "1"
	prURL := ""
	if !merged {
		var prs []struct {
			State  string `json:"state"`
			Head   string `json:"headRefOid"`
			Branch string `json:"headRefName"`
			Base   string `json:"baseRefName"`
			URL    string `json:"url"`
			Cross  bool   `json:"isCrossRepository"`
		}
		if json.Unmarshal([]byte(m["prs"]), &prs) == nil {
			for _, pr := range prs {
				if pr.State == "MERGED" && pr.Head == head && pr.Branch == branch && pr.Base == m["base"] && !pr.Cross {
					merged, prURL = true, pr.URL
					break
				}
			}
		}
	}
	if !merged {
		item.Reason, item.ReasonCode = "Current commits are not confirmed merged", reasonNotMerged
		if m["pr_error"] == "1" {
			item.Reason += "; PR lookup unavailable"
		}
		return item, false
	}
	item.Status, item.Reason, item.ReasonCode = "ready", "Merged and safe to clean up", reasonMerged
	if in.Preview {
		return item, false
	}
	for _, t := range threads {
		s.rt.stop(t.ID)
	}
	ref := "refs/pocket-ai/archive/" + strconv.FormatInt(wt.ID, 10)
	del := "0"
	if in.DeleteBranches {
		del = "1"
	}
	// Rechecks HEAD, branch, registration and files immediately before removal.
	out, stderr, err = shOn(ctx, h, time.Minute, wtCleanupRemove, wt.Path, wt.Repo, branch, head, ref, del)
	if err != nil {
		item.Status, item.Reason, item.ReasonCode = "skipped", "Cleanup stopped: "+scriptErr(stderr, err).Error(), reasonChanged
		return item, true
	}
	// Restore recreates the branch that was actually checked out.
	wt.Branch, wt.Status, wt.ArchivedAt, wt.MergedAt, wt.Setup, wt.ArchiveRef = branch, "archived", store.Now(), store.Now(), "", ref
	if prURL != "" {
		wt.PRURL = prURL
	}
	// Once removal succeeds, finish bookkeeping even if the HTTP client leaves.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.store.UpdateWorktree(saveCtx, wt); err != nil {
		item.Status, item.Reason, item.ReasonCode = "skipped", "Folder removed and recovery saved, but recording the archive failed: "+err.Error(), reasonCheckFailed
		return item, true
	}
	item.Status, item.Reason = "archived", "Cleaned up; conversation and recovery reference kept"
	if in.DeleteBranches && kv(out)["branch_deleted"] != "1" {
		item.Reason += "; local branch retained because it changed or is in use"
	}
	return item, true
}

// cleanupIdle archives a worktree nothing happened in for in.IdleDays: no
// prompt or reply in its conversations, no commit, checkout or file change
// in the checkout, and not created or restored since. Unlike merged cleanup
// it keeps the branch and saves uncommitted work, so Restore brings back
// everything but ignored files. prior, priorCode: why merged cleanup kept
// it. The idle check is the last one, so its code is the one reported.
func (s *Server) cleanupIdle(ctx context.Context, h *store.Host, wt *store.Worktree, threads []*store.Thread, in cleanupInput, prior, priorCode string) cleanupItem {
	item := cleanupItem{ID: wt.ID, Branch: wt.Branch, Status: "skipped"}
	keep := func(code, reason string) cleanupItem {
		if prior != "" && prior != reason {
			reason = prior + "; " + strings.ToLower(reason[:1]) + reason[1:]
		} else if prior == reason && priorCode != "" {
			code = priorCode
		}
		item.Reason, item.ReasonCode = reason, code
		return item
	}
	out, stderr, err := shOn(ctx, h, 90*time.Second, wtIdleInspect, wt.Path, wt.Repo, "")
	if err != nil {
		return keep(reasonCheckFailed, "Could not check for activity: "+scriptErr(stderr, err).Error())
	}
	m := kv(out)
	if m["reason"] != "" {
		return keep(scriptReasonCode(m["reason"]), m["reason"])
	}
	head, branch := m["head"], m["branch"]
	act, err := strconv.ParseInt(m["act"], 10, 64)
	if head == "" || branch == "" || err != nil {
		return keep(reasonCheckFailed, "Could not check for activity")
	}
	item.Branch = branch
	last := time.Unix(act, 0)
	seen := func(at string) {
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil && t.After(last) {
			last = t
		}
	}
	seen(wt.CreatedAt)
	for _, t := range threads {
		seen(t.ActivityAt)
		seen(t.PromptAt)
		seen(t.CreatedAt)
	}
	item.LastActive = last.UTC().Format(time.RFC3339)
	idleFor := time.Since(last)
	if idleFor < time.Duration(in.IdleDays)*24*time.Hour {
		return keep(reasonRecentlyActive, fmt.Sprintf("Last active %s; idle cleanup after %d days", daysAgo(idleFor), in.IdleDays))
	}
	what := "branch and commits"
	if m["dirty"] == "1" {
		what = "branch, commits and uncommitted work"
	}
	idle := fmt.Sprintf("No activity for %d days", int(idleFor.Hours()/24))
	item.Status, item.Reason, item.ReasonCode = "ready", idle+"; can be archived ("+what+" kept)", reasonIdle
	if in.Preview {
		return item
	}
	for _, t := range threads {
		s.rt.stop(t.ID)
	}
	ref := "refs/pocket-ai/archive/" + strconv.FormatInt(wt.ID, 10)
	if _, stderr, err := shOn(ctx, h, 3*time.Minute, wtIdleArchive, wt.Path, wt.Repo, branch, head, m["act"], ref); err != nil {
		item.Status, item.Reason, item.ReasonCode = "skipped", "Cleanup stopped: "+scriptErr(stderr, err).Error(), reasonChanged
		return item
	}
	wt.Branch, wt.Status, wt.ArchivedAt, wt.Setup, wt.ArchiveRef = branch, "archived", store.Now(), "", ref
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.store.UpdateWorktree(saveCtx, wt); err != nil {
		item.Status, item.Reason, item.ReasonCode = "skipped", "Folder removed and recovery saved, but recording the archive failed: "+err.Error(), reasonCheckFailed
		return item
	}
	item.Status, item.Reason = "archived", idle+"; archived with its "+what+" (Restore brings them back)"
	return item
}

func daysAgo(d time.Duration) string {
	switch n := int(d.Hours() / 24); n {
	case 0:
		return "today"
	case 1:
		return "yesterday"
	default:
		return fmt.Sprintf("%d days ago", n)
	}
}

func (s *Server) handleWorktreeCleanupResult(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	var result *cleanupResult
	raw := s.store.UserSetting(r.Context(), me(r), "worktree_cleanup_result")
	_ = json.Unmarshal([]byte(raw), &result)
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) worktreeCleanupLoop(ctx context.Context) {
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.autoCleanupWorktrees(ctx)
			timer.Reset(time.Hour)
		}
	}
}

func (s *Server) autoCleanupWorktrees(ctx context.Context) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return
	}
	for _, u := range users {
		if u.MayRun() {
			s.autoCleanupUser(ctx, u.ID)
		}
	}
}

// autoCleanupUser runs one automatic pass for a person who opted in to
// merged or idle cleanup (or both); also right when they turn one on,
// instead of an hour later.
func (s *Server) autoCleanupUser(ctx context.Context, uid int64) {
	merged := s.store.UserSetting(ctx, uid, "worktree_auto_cleanup") == "1"
	idleDays, _ := strconv.Atoi(s.store.UserSetting(ctx, uid, "worktree_idle_days"))
	if !merged && idleDays <= 0 {
		return
	}
	// Bound a pass across offline hosts and leave shutdown cancellable.
	passCtx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	_, err := s.cleanupWorktrees(passCtx, uid, cleanupInput{DeleteBranches: true, IdleDays: idleDays, IdleOnly: !merged})
	if err != nil && ctx.Err() == nil {
		s.log.Warn("automatic worktree cleanup", "user", uid, "error", fmt.Sprint(err))
	}
}
