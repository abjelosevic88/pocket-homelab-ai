package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/relay"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// sseEvent is one Server-Sent Event.
type sseEvent struct {
	Name string
	Data any
}

// engine owns the live CLI processes (one per active thread), the live
// copies of items that are still streaming, and the SSE subscribers.
type engine struct {
	s   *Server
	ctx context.Context

	mu        sync.Mutex
	runs      map[string]*run                      // thread id → live process
	watchers  map[string]map[chan sseEvent]int64   // thread id → SSE clients of that thread → their person
	userSubs  map[int64]map[chan sseEvent]struct{} // user id → SSE clients of /events
	limits    map[string]*provLimits               // limitsKey (provider[:account]) → plan limit windows
	limitsAt  time.Time                            // last full read (both CLIs)
	limitsMu  sync.Mutex                           // one full read at a time
	starting  map[string]chan struct{}             // thread id → start in progress
	followers map[string]*follower                 // thread id → log follower (follow.go)
	external  map[string]bool                      // thread id → running somewhere else
	extSubs   map[string][]agent.Subagent          // thread id → sub-agents of a session run elsewhere
	extSubsAt map[string]time.Time                 // when extSubs last went out
	takeBack  map[string]*takeBackTry              // thread id → its own held agent being taken back by the follower (held.go)
	active    []agent.ActiveSession                // last scan of the CLIs' session files (running.go)

	turnBy map[string]int64  // thread id → whose message the running turn answers
	notes  map[string]string // thread id → said to the agent with the next message (reconnect.go)

	reconnecting sync.Map // thread id → being taken back from its holder after a restart (held.go)

	rcMu sync.Mutex
	rc   map[string]*rcState // thread id → Remote Control turned on (remote_control.go)

	parkMu    sync.Mutex
	parkWatch map[int64]bool // host id → its parked agents are being watched (park.go)

	sharesMu sync.RWMutex
	shares   map[string]store.SharedThread // thread id → owner and shares (shares.go); nil = not loaded yet
}

// run is one live CLI process attached to a thread.
type run struct {
	threadID string
	userID   int64
	provider string
	account  int64  // the login it runs on (0 = the server's own)
	host     int64  // the machine it runs on (0 = this server)
	hostHome string // its login folder there ("" = the default)
	login    string // limits key of the login its CLI really runs on, when not the thread's (an adopted CLI)
	sess     agent.Session
	cancel   context.CancelFunc

	eventMu   sync.Mutex // drains provider callbacks before rewinding this conversation
	retired   bool
	mu        sync.Mutex
	running   bool
	pending   map[string]bool
	queue     []queued
	live      map[string]*agent.Item // items still streaming
	dirty     map[string]bool
	lastUsed  time.Time
	stale     bool // settings changed: restart after this turn
	turnCount int
	lastText  string // last assistant text of the current turn
	subs      []agent.Subagent
	tasks     []agent.Task // background shell commands and monitors still running
	remote    bool         // Claude Remote Control is on: never idle-stopped
	held      bool         // under pocket-hold: outlives this process (held.go)
	// replaying: an adopted agent's output that was shown before is read
	// again; what it changes is shown once at the end (runSink.Replay)
	replaying bool
	replayed  map[string]bool
	// linkDown: a held agent's connection is down and being retried; sent
	// messages wait in queue until it is back (runSink.Link).
	linkDown   bool
	linkDownAt time.Time
	linkNotice string // the thread's "Lost the connection" notice
	// parkedAt / wokeAt: when its idle connection was last let go and asked
	// back (park.go)
	parkedAt, wokeAt time.Time
	// linkAgent is its place on its machine's link (machine_link_agents.go)
	linkAgent *linkAgent
	// said / saidKind: when the agent last produced something of its own in
	// this turn (text, thinking, a new tool call) and what; quiet: the turn
	// is shown as waiting for its commands (quiet.go)
	said     time.Time
	saidKind string
	quiet    bool
}

// taskHold caps how long background tasks keep an otherwise quiet agent
// alive, in case the CLI never reports one as finished.
const taskHold = 24 * time.Hour

// working: a turn, queued messages or background work the process would take
// down with it (sub-agents, shell commands, monitors). Callers hold r.mu.
func (r *run) working() bool {
	return r.running || len(r.queue) > 0 || len(r.subs) > 0 ||
		(len(r.tasks) > 0 && time.Since(r.lastUsed) < taskHold)
}

type queued struct {
	key string
	in  agent.Input
}

func newRuntime(s *Server) *engine {
	return &engine{s: s, runs: map[string]*run{}, watchers: map[string]map[chan sseEvent]int64{},
		userSubs: map[int64]map[chan sseEvent]struct{}{}, limits: map[string]*provLimits{}, starting: map[string]chan struct{}{},
		followers: map[string]*follower{}, turnBy: map[string]int64{}, external: map[string]bool{}, extSubs: map[string][]agent.Subagent{}, extSubsAt: map[string]time.Time{}, takeBack: map[string]*takeBackTry{}, rc: map[string]*rcState{}, parkWatch: map[int64]bool{}}
}

func (rt *engine) start(ctx context.Context) {
	rt.ctx = ctx
	keys := []string{"claude", "codex", "antigravity"}
	if list, err := rt.s.store.ListAccounts(ctx); err == nil {
		for _, a := range list {
			keys = append(keys, limitsKey(a.Provider, a.ID))
		}
	}
	if list, err := rt.s.store.ListAgentAccounts(ctx); err == nil {
		for _, a := range list {
			keys = append(keys, limitsKey(a.Provider, a.ID))
		}
	}
	// other machines' default logins (their other folders come with the next read)
	if list, err := rt.s.store.ListHosts(ctx); err == nil {
		for _, h := range list {
			keys = append(keys, hostLimitsKey("claude", h.ID, ""), hostLimitsKey("codex", h.ID, ""), hostLimitsKey("antigravity", h.ID, ""))
		}
	}
	for _, p := range keys {
		var l provLimits
		if v := rt.s.store.BoxSetting(ctx, "limits."+p); v != "" && json.Unmarshal([]byte(v), &l) == nil {
			rt.limits[p] = &l
		}
	}
	rt.loadRemote(ctx)
	go rt.reaper(ctx)
	go rt.activeLoop(ctx)
	go rt.flusher(ctx)
}

func (rt *engine) liveCount() int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return len(rt.runs)
}

func (rt *engine) get(threadID string) *run {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.runs[threadID]
}

// decorate fills a thread's live fields.
func (rt *engine) decorate(t *store.Thread) *store.Thread {
	ownSubs := false
	if r := rt.get(t.ID); r != nil {
		r.mu.Lock()
		t.Live = true
		t.Pending = len(r.pending)
		t.Queued = len(r.queue)
		if len(r.subs) > 0 {
			t.Subagents = append([]agent.Subagent(nil), r.subs...)
			ownSubs = true
		}
		if len(r.tasks) > 0 {
			t.Background = append([]agent.Task(nil), r.tasks...)
		}
		if r.quiet && r.running {
			t.Quiet = true
			if len(r.tasks) == 0 {
				t.Background = r.waitingOn()
			}
		}
		t.Reconnecting = r.linkDown
		r.mu.Unlock()
	}
	if _, ok := rt.reconnecting.Load(t.ID); ok {
		t.Reconnecting = true
	}
	if t.HostID == 0 {
		t.Notebook = notebookOfCwd(t.Cwd)
	}
	t.External = rt.isExternal(t.ID)
	t.Reattached = rt.s.isReattached(t.ID)
	t.RemoteControl = rt.rcGet(t.ID)
	if st, ok := rt.sharesOf(t.ID); ok {
		t.Shares, t.OwnerName = st.Shares, st.OwnerName
	} else {
		t.Shares, t.OwnerName = nil, ""
	}
	rt.mu.Lock()
	if subs := rt.extSubs[t.ID]; len(subs) > 0 && !ownSubs {
		t.Subagents = append([]agent.Subagent(nil), subs...)
	}
	rt.mu.Unlock()
	return t
}

// viewing reports whether the thread's owner has it open right now (people
// it is shared with reading along don't count).
func (rt *engine) viewing(t *store.Thread) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, uid := range rt.watchers[t.ID] {
		if uid == t.UserID {
			return true
		}
	}
	return false
}

// ---------- SSE fan-out ----------

func (rt *engine) subscribeThread(threadID string, uid int64) chan sseEvent {
	ch := make(chan sseEvent, 512)
	rt.mu.Lock()
	if rt.watchers[threadID] == nil {
		rt.watchers[threadID] = map[chan sseEvent]int64{}
	}
	rt.watchers[threadID][ch] = uid
	r := rt.runs[threadID]
	rt.mu.Unlock()
	if r != nil && uid == r.userID {
		rt.wake(r, "the thread was opened") // a parked agent: ready before the first message
	}
	return ch
}

func (rt *engine) unsubscribeThread(threadID string, ch chan sseEvent) {
	rt.mu.Lock()
	delete(rt.watchers[threadID], ch)
	if len(rt.watchers[threadID]) == 0 {
		delete(rt.watchers, threadID)
	}
	rt.mu.Unlock()
}

// dropViewer ends the person's streams of a thread (it is no longer shared with them).
func (rt *engine) dropViewer(threadID string, uid int64) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for ch, who := range rt.watchers[threadID] {
		if who == uid {
			deliver(ch, sseEvent{Name: "revoked", Data: map[string]string{"id": threadID}})
		}
	}
}

func (rt *engine) subscribeUser(uid int64) chan sseEvent {
	ch := make(chan sseEvent, 256)
	rt.mu.Lock()
	if rt.userSubs[uid] == nil {
		rt.userSubs[uid] = map[chan sseEvent]struct{}{}
	}
	rt.userSubs[uid][ch] = struct{}{}
	rt.mu.Unlock()
	return ch
}

func (rt *engine) unsubscribeUser(uid int64, ch chan sseEvent) {
	rt.mu.Lock()
	delete(rt.userSubs[uid], ch)
	if len(rt.userSubs[uid]) == 0 {
		delete(rt.userSubs, uid)
	}
	rt.mu.Unlock()
}

func deliver(ch chan sseEvent, ev sseEvent) {
	select {
	case ch <- ev:
	default: // a stuck client misses events; it reloads on reconnect
	}
}

func (rt *engine) toThread(threadID string, ev sseEvent) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for ch := range rt.watchers[threadID] {
		deliver(ch, ev)
	}
}

func (rt *engine) toUser(uid int64, ev sseEvent) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for ch := range rt.userSubs[uid] {
		deliver(ch, ev)
	}
}

// publishThread sends the thread's current state to its viewers and to the
// lists of its owner and of everyone it is shared with. Shared viewers receive
// a sanitized copy without owner-only session controls (e.g. Remote Control).
func (rt *engine) publishThread(t *store.Thread) {
	rt.decorate(t)
	ownerEv := sseEvent{Name: "thread", Data: t}
	viewerEv := sseEvent{Name: "thread", Data: viewerThread(t)}
	rt.mu.Lock()
	for ch, uid := range rt.watchers[t.ID] {
		if uid == t.UserID {
			deliver(ch, ownerEv)
		} else {
			deliver(ch, viewerEv)
		}
	}
	rt.mu.Unlock()
	if t.Source == "panel" {
		return // a panel's participant: in no list, its panel tells the person (panels.go)
	}
	rt.toUser(t.UserID, ownerEv)
	rt.s.notifyMobileBadge(t.UserID)
	for _, uid := range rt.sharers(t.ID) {
		rt.toUser(uid, viewerEv)
	}
}

// ---------- items ----------

// itemJSON is what the API returns for one timeline item.
func itemJSON(it *store.Item) map[string]any {
	out := map[string]any{}
	_ = json.Unmarshal(it.Data, &out)
	out["id"] = it.ID
	out["key"] = it.Key
	out["kind"] = it.Kind
	out["created_at"] = it.CreatedAt
	out["updated_at"] = it.UpdatedAt
	return out
}

func itemBody(it agent.Item) string {
	switch it.Kind {
	case "user", "assistant":
		return it.Text
	}
	return ""
}

// saveItem persists an item and tells the thread's viewers.
func (rt *engine) saveItem(threadID string, it agent.Item) *store.Item {
	data, _ := json.Marshal(it)
	st, err := rt.s.store.UpsertItem(rt.ctx, threadID, it.Key, it.Kind, data, itemBody(it))
	if err != nil {
		rt.s.log.Error("save item", "thread", threadID, "err", err)
		return nil
	}
	rt.toThread(threadID, sseEvent{Name: "item", Data: itemJSON(st)})
	if it.Kind == "tool" && it.Tool != nil && it.Tool.Kind == "file" && it.Tool.Status == "done" {
		go rt.s.keepSent(threadID, it) // a copy before the agent changes or removes it
	}
	return st
}

// liveItems returns the streaming items of a thread (for GET and SSE snapshots).
func (rt *engine) liveItems(threadID string) map[string]agent.Item {
	r := rt.get(threadID)
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]agent.Item{}
	for k, it := range r.live {
		out[k] = *it
	}
	return out
}

// flusher writes streaming items to the database every two seconds so a
// reload mid-turn shows close to what is on screen.
func (rt *engine) flusher(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		rt.mu.Lock()
		runs := make([]*run, 0, len(rt.runs))
		for _, r := range rt.runs {
			runs = append(runs, r)
		}
		rt.mu.Unlock()
		for _, r := range runs {
			rt.flush(r)
			rt.checkQuiet(r)
			rt.handQueued(r)
		}
	}
}

func (rt *engine) flush(r *run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.retired {
		return
	}
	var items []agent.Item
	for k := range r.dirty {
		if it := r.live[k]; it != nil {
			items = append(items, *it)
		}
		delete(r.dirty, k)
	}
	for _, it := range items {
		data, _ := json.Marshal(it)
		_, _ = rt.s.store.UpsertItem(rt.ctx, r.threadID, it.Key, it.Kind, data, itemBody(it))
	}
}

// ---------- starting and sending ----------

func (rt *engine) systemPrompt(ctx context.Context, uid int64) string {
	st, _ := rt.s.store.GetSettings(ctx, uid)
	base := "You are being used through Pocket AI, a web and phone interface to the coding-agent CLIs on this server. " +
		"The person often reads on a phone: keep answers short, put the conclusion first, and use compact Markdown " +
		"(short lists, small tables, code blocks only for commands or code)."
	if strings.TrimSpace(st.SystemPrompt) != "" {
		return base + "\n\n" + st.SystemPrompt
	}
	return base
}

// ensure returns the live process of a thread, starting (or resuming) it if needed.
func (rt *engine) ensure(t *store.Thread) (*run, error) {
	unlock, err := rt.s.useWorktreeFolder(rt.ctx, t.HostID, t.WorktreeID, t.Cwd)
	if err != nil {
		return nil, err
	}
	defer unlock()
	return rt.ensureUnlocked(t)
}

func (rt *engine) ensureUnlocked(t *store.Thread) (*run, error) {
	if rt.get(t.ID) == nil {
		// never a second process next to one from before a restart (reconnect.go)
		rt.s.re.waitPending(t.ID)
		if rt.s.isReattached(t.ID) {
			return nil, errLeftoverWorks
		}
	}
	return rt.ensureRun(t)
}

// ensureRun is ensure without the wait for a check after a restart: for
// the check itself, taking an agent back from its holder (held.go).
func (rt *engine) ensureRun(t *store.Thread) (*run, error) {
	for {
		rt.mu.Lock()
		if r := rt.runs[t.ID]; r != nil {
			rt.mu.Unlock()
			return r, nil
		}
		if wait := rt.starting[t.ID]; wait != nil {
			rt.mu.Unlock()
			<-wait
			continue
		}
		done := make(chan struct{})
		rt.starting[t.ID] = done
		rt.mu.Unlock()
		r, err := rt.startRun(t)
		rt.mu.Lock()
		delete(rt.starting, t.ID)
		if r != nil {
			rt.runs[t.ID] = r
		}
		rt.mu.Unlock()
		close(done)
		if err == nil {
			rt.enforceMax(t.ID)
			if rt.remoteWanted(t.ID) {
				go func() { _ = rt.attachRemote(t.ID) }()
			}
		}
		return r, err
	}
}

func (rt *engine) startRun(t *store.Thread) (*run, error) {
	if t.WorktreeID != 0 {
		if wt, err := rt.s.store.GetWorktreeAny(rt.ctx, t.WorktreeID); err == nil && wt.Status != "active" {
			return nil, badRequest("this thread's worktree (" + wt.Branch + ") is archived; restore it from the worktree panel to continue here")
		}
	}
	h, err := rt.s.host(rt.ctx, t.HostID)
	if err != nil {
		return nil, err
	}
	if h != nil {
		if !rt.s.mayUseHost(rt.ctx, t.UserID, h) {
			return nil, errForbidden("that server belongs to someone else, so this conversation cannot run there")
		}
		return rt.startRemote(t, h)
	}
	if fi, err := os.Stat(t.Cwd); err != nil || !fi.IsDir() {
		return nil, &folderGoneError{dir: t.Cwd, unmounted: localUnmounted(t.Cwd)}
	}
	if err := rt.s.checkRunFor(rt.ctx, t); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(rt.ctx)
	r := &run{threadID: t.ID, userID: t.UserID, provider: t.Provider, account: t.AccountID, cancel: cancel, pending: map[string]bool{},
		live: map[string]*agent.Item{}, dirty: map[string]bool{}, lastUsed: time.Now()}
	o := rt.baseOptions(ctx, t)
	// The account's folder, with the session in it (it may have been
	// started on another login).
	o.Env = append(o.Env, rt.s.accountEnv(ctx, t.Provider, t.AccountID)...)
	if ag, ok := agent.ACPAgentByID(t.Provider); ok && ag.Logins {
		o.LoginDir = rt.s.acpLoginDir(ctx, t.Provider, t.AccountID) // which login here
	}
	if err := rt.s.ensureSession(ctx, t, o.ResumeID); err != nil {
		cancel()
		return nil, err
	}
	sink := &runSink{rt: rt, r: r}
	pin := rt.holdFor(ctx, t, nil, &o)
	if pin != nil && pin.Login != "" && pin.Login != threadLogin(t, nil) {
		r.login, r.stale = pin.Login, true // mid-turn on the old login: it ends there, then moves
	}
	rt.costBase(ctx, t, nil, &o)
	if t.Source == "ask" {
		if err := rt.s.preparePocketTools(ctx, t, sink, &o, pin); err != nil {
			cancel()
			return nil, err
		}
	} else if err := rt.s.preparePocketTools(ctx, t, sink, &o, pin); err != nil {
		// The person's app connection is shared with ordinary coding threads
		// (Core still checks access and the proxy still gates writes), next to
		// the agent tools. preparePocketTools notes what is missing.
		rt.s.log.Warn("Pocket tools unavailable", "thread", t.ID, "err", err)
	}
	switch t.Provider {
	case "claude":
		o.Bin = rt.s.cfg.ClaudeBin
	case "codex":
		o.Bin = rt.s.cfg.CodexBin
	}
	// an ACP agent finds its own bin; its keys come with accountEnv
	r.sess, err = startSession(ctx, t.Provider, threadLogin(t, nil), o, sink)
	if err != nil {
		cancel()
		return nil, err
	}
	r.held = o.Hold != nil
	rt.s.log.Info("agent started", "thread", t.ID, "provider", t.Provider, "held", r.held, "adopted", pin != nil, "account", t.AccountID, "model", t.Model, "mode", t.Mode, "resume", o.ResumeID != "", "cwd", t.Cwd)
	return r, nil
}

// baseOptions: what every start of a thread gets, wherever it runs.
func (rt *engine) baseOptions(ctx context.Context, t *store.Thread) agent.Options {
	o := agent.Options{Cwd: t.Cwd, Model: t.Model, Effort: t.Effort, Mode: t.Mode, Speed: t.Speed, ResumeID: t.ProviderSessionID,
		SystemPrompt: rt.systemPrompt(ctx, t.UserID), Env: []string{"POCKET_AI=1"}, Log: rt.s.log}
	o.SystemPrompt += rt.s.threadContextPrompt(ctx, t) // what the app that prepared it added: link_threads.go
	o.SystemPrompt += rt.s.notebookPrompt(ctx, t)      // a notebook's chat: answer from its sources (notebooks.go)
	// A separate provider session isolates future messages, but its copied
	// transcript can still contain promises to finish the parent's work. Apply
	// the scope boundary on every start, including existing forks after restart.
	if t.Source == "fork" || strings.HasPrefix(t.SourceRef, "fork:") {
		o.SystemPrompt += forkScopePrompt
	}
	if o.ResumeID == "" && strings.HasPrefix(t.SourceRef, "fork:") {
		o.ResumeID, o.Fork = strings.TrimPrefix(t.SourceRef, "fork:"), true
	}
	return o
}

// costBase tells a Claude start where the CLI's running cost begins, so a
// turn is not charged again for everything the session cost before: a new
// process restores the total its session file saved (also for a fork), a
// held process taken back goes on from its total at Pocket AI's last turn.
func (rt *engine) costBase(ctx context.Context, t *store.Thread, h *store.Host, o *agent.Options) {
	if t.Provider != "claude" || o.ResumeID == "" {
		return
	}
	read := func() (float64, bool) {
		if h != nil {
			out, _, err := remoteOf(h).Run(agent.Repeatable(ctx), 20*time.Second, agent.RemoteClaudeCostSh, t.HostHome, o.ResumeID)
			if err != nil {
				return 0, false
			}
			return agent.ParseCostState(out)
		}
		dir, _ := rt.s.accountHome(ctx, t.Provider, t.AccountID)
		path, err := agent.FindClaude(dir, o.ResumeID)
		if err != nil {
			return 0, false
		}
		return agent.ClaudeSessionCost(path)
	}
	saved, ok := read()
	last, known := 0.0, t.Usage.CLISession == o.ResumeID && t.Usage.CLICost > 0
	if known {
		last = t.Usage.CLICost
	}
	// The process of this session that was just stopped saves its total as
	// it exits: give it a moment rather than count its turns again.
	for i := 0; h == nil && known && saved < last-1e-6 && i < 20; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
		saved, ok = read()
	}
	if ok {
		o.CostBase = saved
	}
	o.HeldCost = o.CostBase // taken back before Pocket AI kept the total: at least not the restored part
	if known {
		o.HeldCost = last
	}
}

const forkScopePrompt = `

This conversation is an independent fork of an earlier conversation. The copied history is background context, not a queue of work to continue. Follow the user's requests made in this fork, with their latest request determining the current scope.
Promises, unfinished tasks, queued instructions, and background-task notifications inherited from the original conversation do not authorize work here. Do not resume, restart, or duplicate earlier jobs, tests, builds, deployments, or uploads unless the user explicitly requests that work in this fork. An unrelated new question does not authorize continuing the original task alongside the answer.
The user may explicitly ask to continue earlier work in this fork; then use the inherited context to do so. Keep following work requested in this fork across subsequent turns and restarts.
The original conversation may still be running. A shared working directory does not make its processes or tasks belong to this fork. Do not stop or manage them, or claim their results as this fork's work, unless the user asks here. Forking separates conversation history; it does not create an isolated filesystem.
`

// startRemote starts the CLI on another machine over ssh (hosts.go). The
// remote's own login is used; Pocket app tools stay here (their endpoint is
// on this server's loopback), and the session file lives over there.
func (rt *engine) startRemote(t *store.Thread, h *store.Host) (*run, error) {
	if why := hostMissing(h, t.Provider, t.HostHome); why != "" && h.Info.OK {
		return nil, badRequest(h.Name + ": " + why + " — install it there and check it again in Settings → Machines")
	}
	// The folder may be gone there (moved, cleaned up): say so plainly
	// instead of letting the CLI fail on "cd" every time.
	if t.Cwd != "" {
		out, errOut, err := remoteOf(h).Run(agent.Repeatable(rt.ctx), 20*time.Second, remoteFolderCheck, t.Cwd)
		if err != nil {
			return nil, badRequest(h.Name + ": " + sshError(errOut, err))
		}
		if strings.TrimSpace(out) != "there" {
			fstab, mounts, _ := strings.Cut(out, "@@mounts\n")
			fstab = strings.TrimPrefix(fstab, "@@fstab\n")
			return nil, &folderGoneError{dir: t.Cwd, host: h.Name, unmounted: unmountedFor(t.Cwd, fstab, mounts)}
		}
	}
	ctx, cancel := context.WithCancel(rt.ctx)
	r := &run{threadID: t.ID, userID: t.UserID, provider: t.Provider, host: h.ID, hostHome: t.HostHome, cancel: cancel, pending: map[string]bool{},
		live: map[string]*agent.Item{}, dirty: map[string]bool{}, lastUsed: time.Now()}
	if t.HostHome != "" && !agent.ValidHostHome(t.Provider, h.Info.Home, t.HostHome) {
		cancel()
		return nil, badRequest(h.Name + ": " + t.HostHome + " is not a " + t.Provider + " login folder there")
	}
	o := rt.baseOptions(ctx, t)
	o.Remote = remoteOf(h)
	o.Remote.Slot = t.ID // ends this thread's process from a connection that dropped unnoticed there
	o.Bin = hostBin(h, t.Provider)
	o.Env = append(o.Env, agent.HomeEnv(t.Provider, t.HostHome)...) // which login there
	acp := agent.IsACP(t.Provider)
	if acp {
		o.LoginDir = t.HostHome // told by a flag, not the environment
		// the last check of the machine may be from before it was installed
		// there (or from before Pocket AI knew the agent): look now
		if out, errOut, err := remoteOf(h).Run(agent.Repeatable(ctx), 30*time.Second, `command -v "$1" >/dev/null 2>&1 && echo there`, o.Bin); err != nil && strings.TrimSpace(out) != "there" {
			cancel()
			if strings.TrimSpace(errOut) != "" && !strings.Contains(errOut, "not found") {
				return nil, badRequest(h.Name + ": " + sshError(errOut, err))
			}
			return nil, badRequest(providerName(t.Provider) + " is not installed on " + h.Name + ": install it in Settings → Machines")
		}
	}
	if o.ResumeID != "" && !acp {
		// switched to another login there (or imported from one): its folder
		// needs the session file to resume it
		if _, errOut, err := remoteOf(h).Run(ctx, 2*time.Minute, remoteEnsureSession, t.Provider, t.HostHome, o.ResumeID); err != nil {
			cancel()
			return nil, badRequest(h.Name + ": could not bring the conversation to that login: " + sshError(errOut, err))
		}
	}
	o.SystemPrompt = strings.Replace(o.SystemPrompt, "the coding-agent CLIs on this server", "the coding-agent CLIs on the person's machines", 1) +
		"\nThis conversation runs on the machine \"" + h.Name + "\" (" + firstNonEmpty(h.Info.Hostname, h.Target) + "), reached over ssh from the Pocket AI server."
	sink := &runSink{rt: rt, r: r}
	pin := rt.holdFor(ctx, t, h, &o)
	if pin != nil && pin.Login != "" && pin.Login != threadLogin(t, h) {
		r.login, r.stale = pin.Login, true
	}
	rt.costBase(ctx, t, h, &o)
	// Pocket app tools: their endpoint is on this server's loopback, so the
	// ssh connection carries it to the remote machine's loopback.
	tools := false
	if t.Source != "ask" {
		prompt := o.SystemPrompt
		if err := rt.s.preparePocketTools(ctx, t, sink, &o, pin); err != nil {
			rt.s.log.Warn("Pocket tools unavailable", "thread", t.ID, "host", h.Name, "err", err)
		} else if err := remotePocketTools(&o, pin); err != nil {
			rt.s.log.Warn("Pocket tools not forwarded", "thread", t.ID, "host", h.Name, "err", err)
			o.MCPConfig, o.SystemPrompt = "", prompt
		} else {
			tools = true
		}
	}
	if !tools {
		o.SystemPrompt += " Pocket app tools are not available here; for Pocket app data, the person can use a conversation on the Pocket AI server."
	}
	// held: each of its connections goes over the machine's link or its own
	// ssh, as the link says (machine_link_agents.go)
	if o.Hold != nil {
		port, local := 0, ""
		if tools {
			port, local = forwardPorts(o.Remote.Forwards)
		}
		r.linkAgent = rt.s.links.wireAgent(ctx, h, t.ID, &o, port, local)
	}
	var err error
	r.sess, err = startSession(ctx, t.Provider, threadLogin(t, h), o, sink)
	if err != nil {
		cancel()
		rt.s.links.untrackAgent(h.ID, r.linkAgent, false)
		return nil, err
	}
	rt.s.links.attachAgent(h.ID, r.linkAgent, r.sess, rt.catchUpPriority(r), func(text string) {
		rt.saveItem(r.threadID, agent.Item{Key: "linktools-" + uuid.NewString()[:8], Kind: "notice", Level: "warn", Text: text})
	})
	r.held = o.Hold != nil
	rt.s.log.Info("agent started", "thread", t.ID, "provider", t.Provider, "host", h.Name, "held", r.held, "adopted", pin != nil, "login", firstNonEmpty(t.HostHome, "default"), "model", t.Model, "mode", t.Mode, "resume", o.ResumeID != "", "cwd", t.Cwd, "pocket_tools", tools)
	return r, nil
}

// stop ends a thread's process (it resumes on the next message).
func (rt *engine) stop(threadID string) {
	rt.mu.Lock()
	r := rt.runs[threadID]
	delete(rt.runs, threadID)
	rt.mu.Unlock()
	if r != nil {
		rt.flush(r)
		_ = r.sess.Close()
		r.cancel()
	}
}

// isBusy reports whether a thread currently has active work, pending requests,
// Remote Control, or is being driven externally.
func (rt *engine) isBusy(threadID string) bool {
	if rt.isExternal(threadID) || rt.remoteWanted(threadID) {
		return true
	}
	r := rt.get(threadID)
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.working() || r.remote || len(r.pending) > 0
}

// stopIdle stops a thread's process if it is running and idle (no active turn,
// queued messages, background work, pending requests, or Remote Control).
func (rt *engine) stopIdle(threadID string) bool {
	if rt.isExternal(threadID) || rt.remoteWanted(threadID) {
		return false
	}
	rt.mu.Lock()
	r := rt.runs[threadID]
	if r == nil {
		rt.mu.Unlock()
		return false
	}
	r.mu.Lock()
	if r.working() || r.remote || len(r.pending) > 0 {
		r.mu.Unlock()
		rt.mu.Unlock()
		return false
	}
	delete(rt.runs, threadID)
	r.mu.Unlock()
	rt.mu.Unlock()
	rt.flush(r)
	_ = r.sess.Close()
	r.cancel()
	return true
}

// reaper stops processes that sat idle longer than IDLE_TIMEOUT.
func (rt *engine) reaper(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			rt.mu.Lock()
			ids := make([]string, 0, len(rt.runs))
			for id := range rt.runs {
				ids = append(ids, id)
			}
			rt.mu.Unlock()
			for _, id := range ids {
				rt.stop(id)
			}
			return
		case <-t.C:
		}
		for _, id := range rt.idle(rt.s.cfg.IdleTimeout) {
			rt.s.log.Info("agent idle, stopping", "thread", id)
			rt.stop(id)
		}
		rt.parkIdle()
	}
}

// idle lists threads whose process has done nothing for at least d, oldest first.
func (rt *engine) idle(d time.Duration) []string {
	type cand struct {
		id   string
		last time.Time
	}
	var c []cand
	rt.mu.Lock()
	for id, r := range rt.runs {
		r.mu.Lock()
		if !r.working() && !r.remote && len(r.pending) == 0 && time.Since(r.lastUsed) >= d {
			c = append(c, cand{id, r.lastUsed})
		}
		r.mu.Unlock()
	}
	rt.mu.Unlock()
	sort.Slice(c, func(i, j int) bool { return c[i].last.Before(c[j].last) })
	out := make([]string, len(c))
	for i, x := range c {
		out[i] = x.id
	}
	return out
}

// enforceMax stops the oldest idle agents while more than MaxLive run. keep
// is the one just started: it has not had its first message yet, so it looks
// idle, and when every other agent is busy or remote-controlled it would be
// the only candidate and end the moment it starts.
func (rt *engine) enforceMax(keep string) {
	max := rt.s.cfg.MaxLive
	if max <= 0 {
		return
	}
	over := rt.liveCount() - max
	if over <= 0 {
		return
	}
	for _, id := range rt.idle(0) {
		if over <= 0 {
			break
		}
		if id == keep {
			continue
		}
		rt.stop(id)
		over--
	}
}

// send hands a message to the thread's agent, or queues it while a turn runs.
// The user item is written by the caller.
func (rt *engine) send(t *store.Thread, key string, in agent.Input, sendNow ...bool) (bool, error) {
	unlock, err := rt.s.useWorktreeFolder(rt.ctx, t.HostID, t.WorktreeID, t.Cwd)
	if err != nil {
		return false, err
	}
	defer unlock()
	r, err := rt.ensureUnlocked(t)
	if err != nil {
		return false, err
	}
	// Match the global -> run lock order used by the idle reaper.
	rt.mu.Lock()
	r.mu.Lock()
	waiting := r.running || len(r.queue) > 0 || r.linkDown
	// Update the item before exposing it to next(): a quick interruption must
	// not be followed by a late write that marks an already-sent item queued.
	if st, err := rt.s.store.GetItem(rt.ctx, t.ID, key); err == nil {
		var it agent.Item
		if json.Unmarshal(st.Data, &it) == nil && it.Queued != waiting {
			it.Queued = waiting
			data, _ := json.Marshal(it)
			if saved, err := rt.s.store.UpsertItem(rt.ctx, t.ID, key, it.Kind, data, itemBody(it)); err == nil {
				for ch := range rt.watchers[t.ID] {
					deliver(ch, sseEvent{Name: "item", Data: itemJSON(saved)})
				}
			}
		}
	}
	if waiting {
		if r.linkDown && r.linkNotice == "" {
			r.linkNotice = "link-" + uuid.NewString()[:8]
			go rt.linkNotice(r, r.linkNotice)
		}
		now := len(sendNow) > 0 && sendNow[0]
		q := queued{key: key, in: in}
		if now {
			r.queue = append([]queued{q}, r.queue...)
		} else {
			r.queue = append(r.queue, q)
		}
		running := r.running
		r.mu.Unlock()
		rt.mu.Unlock()
		rt.publishThread(t)
		if now {
			if !running {
				rt.next(r)
			} else if rt.steer(r, key) == nil {
				return false, nil
			}
		}
		return true, nil
	}
	r.running = true
	r.lastUsed = time.Now()
	r.lastText = ""
	r.mu.Unlock()
	rt.mu.Unlock()
	in = rt.withMemory(r, in, rt.setTurnSender(t.ID, key, t.UserID))
	if err := r.sess.Send(in); err != nil {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
		rt.stop(t.ID)
		return false, err
	}
	return false, nil
}

// next sends the first queued message after a turn ended.
func (rt *engine) next(r *run) {
	r.mu.Lock()
	if len(r.queue) == 0 || r.running || r.linkDown {
		r.mu.Unlock()
		return
	}
	q := r.queue[0]
	r.queue = r.queue[1:]
	r.running = true
	r.lastUsed = time.Now()
	r.lastText = ""
	r.mu.Unlock()
	if st, err := rt.s.store.GetItem(rt.ctx, r.threadID, q.key); err == nil {
		// it goes out now: move it from where it was typed (mid-turn) to the
		// end of the conversation
		var it agent.Item
		_ = json.Unmarshal(st.Data, &it)
		it.Queued = false
		_ = rt.s.store.DeleteItem(rt.ctx, r.threadID, q.key)
		rt.toThread(r.threadID, sseEvent{Name: "item_removed", Data: map[string]string{"key": q.key}})
		rt.saveItem(r.threadID, it)
	}
	q.in = rt.withMemory(r, q.in, rt.setTurnSender(r.threadID, q.key, r.userID))
	if err := r.sess.Send(q.in); err != nil {
		r.mu.Lock()
		r.running = false
		r.mu.Unlock()
		rt.s.log.Warn("send queued message", "thread", r.threadID, "err", err)
	}
}

// busyCount is how many threads have a turn running or messages waiting.
func (rt *engine) busyCount() int { return rt.busy(true) }

// busy counts working threads; without held ones, those a restart would cut
// off (a held agent works on and is taken back).
func (rt *engine) busy(held bool) int {
	rt.mu.Lock()
	runs := make([]*run, 0, len(rt.runs))
	for _, r := range rt.runs {
		runs = append(runs, r)
	}
	rt.mu.Unlock()
	n := 0
	for _, r := range runs {
		r.mu.Lock()
		if r.working() && (held || !r.held) {
			n++
		}
		r.mu.Unlock()
	}
	return n
}

// sendNow hands a queued message to the running turn (steer), or sends it
// at once when nothing runs.
func (rt *engine) sendNow(threadID, key string) error {
	r := rt.get(threadID)
	if r == nil {
		return badRequest("that message is no longer queued")
	}
	r.mu.Lock()
	i := -1
	for j, q := range r.queue {
		if q.key == key {
			i = j
		}
	}
	if i < 0 {
		r.mu.Unlock()
		return badRequest("that message is no longer queued")
	}
	q := r.queue[i]
	r.queue = append([]queued{q}, append(r.queue[:i:i], r.queue[i+1:]...)...)
	running := r.running
	r.mu.Unlock()
	if !running {
		rt.next(r)
		return nil
	}
	return rt.steer(r, key)
}

// steer hands a queued message to the turn that is running, the way typing
// into the terminal does: Claude Code takes it in at the next step (after the
// tool call in progress), Codex through turn/steer. The turn is never
// interrupted, so the agent reads it as more instructions, not as a stop.
// Antigravity takes it as a new prompt that carries the turn on (its commands
// go on). The other ACP agents (Gemini CLI, OpenCode, Qwen …) take nothing
// while a turn runs: their turn is stopped and the message goes out first
// once it has. An error (the message stays queued for after the turn) if it
// cannot go in.
func (rt *engine) steer(r *run, key string) error {
	r.mu.Lock()
	i := -1
	for j, q := range r.queue {
		if q.key == key {
			i = j
		}
	}
	if i < 0 || !r.running || r.linkDown {
		r.mu.Unlock()
		if r.linkDown {
			return badRequest("the agent's machine is not reachable right now; the message goes out when it is back")
		}
		return badRequest("that message is no longer queued")
	}
	q := r.queue[i]
	r.queue = append(r.queue[:i:i], r.queue[i+1:]...)
	r.lastUsed = time.Now()
	r.mu.Unlock()
	in := rt.withMemory(r, q.in, rt.setTurnSender(r.threadID, q.key, r.userID))
	if err := r.sess.Send(in); err != nil {
		// e.g. Codex's turn ended just now: it goes first after this turn
		r.mu.Lock()
		r.queue = append([]queued{q}, r.queue...)
		r.mu.Unlock()
		if errors.Is(err, agent.ErrACPBusy) {
			// no steering in ACP: stop the turn; when it has ended, the
			// queue (this message first) goes out (TurnDone → next)
			if ierr := r.sess.Interrupt(); ierr != nil {
				rt.s.log.Warn("send now: stop the turn", "thread", r.threadID, "err", ierr)
				return badRequest("could not stop the agent to hand it this message; it goes out when the agent is done")
			}
			return nil
		}
		rt.s.log.Warn("steer message", "thread", r.threadID, "err", err)
		rt.next(r)
		return badRequest("the agent did not take it now (" + oneLine(err.Error(), 160) + "); it goes out first when the agent is done")
	}
	// the agent goes to work on it: not quiet, and the next one waits its turn
	r.mu.Lock()
	r.spoke("")
	r.mu.Unlock()
	if st, err := rt.s.store.GetItem(rt.ctx, r.threadID, q.key); err == nil {
		var it agent.Item
		if json.Unmarshal(st.Data, &it) == nil && it.Queued {
			it.Queued = false
			if agent.IsACP(r.provider) {
				// it may have waited long: it goes where it was handed over,
				// not where it was typed (as a message sent after the turn does)
				_ = rt.s.store.DeleteItem(rt.ctx, r.threadID, q.key)
				rt.toThread(r.threadID, sseEvent{Name: "item_removed", Data: map[string]string{"key": q.key}})
			}
			rt.saveItem(r.threadID, it)
		}
	}
	if t, err := rt.s.store.GetThread(rt.ctx, r.userID, r.threadID); err == nil {
		rt.publishThread(t)
	}
	return nil
}

// dropQueued removes one queued (or unsent) message.
func (rt *engine) dropQueued(threadID, key string) {
	if r := rt.get(threadID); r != nil {
		r.mu.Lock()
		for j, q := range r.queue {
			if q.key == key {
				r.queue = append(r.queue[:j:j], r.queue[j+1:]...)
				break
			}
		}
		r.mu.Unlock()
	}
	_ = rt.s.store.DeleteItem(rt.ctx, threadID, key)
	rt.toThread(threadID, sseEvent{Name: "item_removed", Data: map[string]string{"key": key}})
}

// clearQueue drops queued messages (and their timeline entries).
func (rt *engine) clearQueue(threadID string) {
	r := rt.get(threadID)
	if r == nil {
		return
	}
	r.mu.Lock()
	q := r.queue
	r.queue = nil
	r.mu.Unlock()
	for _, x := range q {
		_ = rt.s.store.DeleteItem(rt.ctx, threadID, x.key)
		rt.toThread(threadID, sseEvent{Name: "item_removed", Data: map[string]string{"key": x.key}})
	}
}

// respond answers a pending request.
func (rt *engine) respond(t *store.Thread, reqID string, resp agent.Response) error {
	r := rt.get(t.ID)
	if r == nil {
		return badRequest("the agent is no longer running; send a new message instead")
	}
	r.mu.Lock()
	ok := r.pending[reqID]
	r.mu.Unlock()
	if !ok {
		return badRequest("that request is no longer waiting")
	}
	if resp.Decision == "defer" {
		return rt.deferPending(t, r, reqID)
	}
	var answerErr error
	if strings.HasPrefix(reqID, "ask-") {
		answerErr = rt.s.answerAsk(t, reqID, resp)
	} else {
		answerErr = r.sess.Respond(reqID, resp)
	}
	if answerErr != nil {
		return answerErr
	}
	r.mu.Lock()
	delete(r.pending, reqID)
	r.lastUsed = time.Now()
	left := len(r.pending)
	r.mu.Unlock()
	if st, err := rt.s.store.GetItem(rt.ctx, t.ID, "req-"+reqID); err == nil {
		var it agent.Item
		_ = json.Unmarshal(st.Data, &it)
		if it.Request != nil {
			switch {
			case resp.Decision == "deny":
				it.Request.Status = "denied"
			case it.Request.Type == "question":
				it.Request.Status = "answered"
			default:
				it.Request.Status = "allowed"
			}
			it.Request.Answer = resp
			rt.saveItem(t.ID, it)
		}
	}
	if left == 0 {
		rt.setStatus(t.ID, "running", "")
	} else {
		if th, err := rt.s.store.GetThreadAny(rt.ctx, t.ID); err == nil {
			rt.publishThread(th)
		}
	}
	return nil
}

// deferPending answers a waiting request "not now": its person went away.
func (rt *engine) deferPending(t *store.Thread, r *run, reqID string) error {
	st, err := rt.s.store.GetItem(rt.ctx, t.ID, "req-"+reqID)
	if err != nil {
		return badRequest("that request is no longer waiting")
	}
	var it agent.Item
	if json.Unmarshal(st.Data, &it) != nil || it.Request == nil {
		return badRequest("that request is no longer waiting")
	}
	req := *it.Request
	uid := r.userID
	if req.ForID != 0 {
		uid = req.ForID
	}
	if strings.HasPrefix(reqID, "ask-") {
		err = rt.s.answerAsk(t, reqID, agent.Response{Decision: "defer"}) // the tool call saves it (assistant_tools.go)
	} else {
		msg := awayDeferText
		if req.Type == "question" {
			msg = awayQuestionText
		}
		if err = r.sess.Respond(reqID, agent.Response{Decision: "defer", Message: msg}); err == nil {
			rt.s.saveDeferred(t.ID, req, uid, awayMatch(req.ToolName, req.Input))
		}
	}
	if err != nil {
		return err
	}
	r.mu.Lock()
	delete(r.pending, reqID)
	r.lastUsed = time.Now()
	left := len(r.pending)
	r.mu.Unlock()
	if left == 0 {
		rt.setStatus(t.ID, "running", "")
	}
	return nil
}

// setMode switches the permission mode of a live thread and answers the
// pending permission requests the new mode would have allowed.
func (rt *engine) setMode(t *store.Thread, mode string) {
	r := rt.get(t.ID)
	if r == nil {
		return // the next process starts with the new mode
	}
	if err := r.sess.SetMode(mode); err != nil {
		rt.s.log.Warn("set mode", "thread", t.ID, "err", err)
		r.mu.Lock()
		r.stale = true // restart with the new flags after this turn
		r.mu.Unlock()
		return
	}
	rt.allowPending(t, r, mode)
}

func (rt *engine) allowPending(t *store.Thread, r *run, mode string) {
	r.mu.Lock()
	ids := make([]string, 0, len(r.pending))
	for id := range r.pending {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		// App writes always require a decision on this exact operation.
		if strings.HasPrefix(id, "ask-") {
			continue
		}
		st, err := rt.s.store.GetItem(rt.ctx, t.ID, "req-"+id)
		if err != nil {
			continue
		}
		var it agent.Item
		_ = json.Unmarshal(st.Data, &it)
		if it.Request == nil || it.Request.Type != "permission" || !modeAllows(mode, it.Request.ToolName) {
			continue
		}
		if err := rt.respond(t, id, agent.Response{Decision: "allow"}); err != nil {
			rt.s.log.Warn("auto-allow after mode change", "thread", t.ID, "err", err)
		}
	}
}

// modeAllows reports whether a permission mode would not have asked for this tool.
func modeAllows(mode, tool string) bool {
	switch mode {
	case "bypassPermissions", "full-access":
		return true
	case "acceptEdits":
		switch tool {
		case "Edit", "MultiEdit", "Write", "NotebookEdit", "Edit files":
			return true
		}
	}
	return false
}

func (rt *engine) interrupt(threadID string) error {
	r := rt.get(threadID)
	if r == nil {
		return nil
	}
	r.mu.Lock()
	running := r.running
	r.mu.Unlock()
	if !running {
		return nil
	}
	return r.sess.Interrupt()
}

// setStatus updates a thread's status and tells everyone.
func (rt *engine) setStatus(threadID, status, errMsg string) *store.Thread {
	t, err := rt.s.store.GetThreadAny(rt.ctx, threadID)
	if err != nil {
		return nil
	}
	t.Status, t.Error = status, errMsg
	t.ActivityAt = store.Now()
	if status == "error" && !rt.viewing(t) {
		// unseen until opened: only then is it in Needs you (a failure
		// already looked at stays marked in the list, not in Needs you)
		t.Unread = true
	}
	_ = rt.s.store.UpdateThread(rt.ctx, t)
	rt.publishThread(t)
	return t
}

// ---------- the sink: what the CLI does ----------

type runSink struct {
	rt *engine
	r  *run
}

func (k *runSink) Item(it agent.Item) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	r := k.r
	r.mu.Lock()
	r.lastUsed = time.Now()
	// a tool call already on screen that changes is its command, not the agent
	// (nor is the closing copy of a text that streamed in already)
	prev := r.live[it.Key]
	own := it.Kind == "tool" && prev == nil ||
		(it.Kind == "assistant" || it.Kind == "thinking") && (prev == nil || it.Text != "" && it.Text != prev.Text)
	if own && r.spoke(it.Kind) {
		defer k.rt.republish(r.threadID)
	}
	streaming := (it.Kind == "assistant" || it.Kind == "thinking") && it.Text == "" ||
		it.Kind == "tool" && it.Tool != nil && it.Tool.Status == "running"
	if streaming {
		cp := it
		if prev := r.live[it.Key]; prev != nil && prev.Text != "" && cp.Text == "" {
			cp.Text = prev.Text
		}
		r.live[it.Key] = &cp
	} else {
		delete(r.live, it.Key)
		delete(r.dirty, it.Key)
	}
	if it.Kind == "assistant" && it.Text != "" {
		r.lastText = it.Text
	}
	if r.replaying && streaming {
		// shown before: rebuilt out of view, shown once when the replay ends
		r.replayed[it.Key] = true
		r.mu.Unlock()
		return
	}
	if r.replaying {
		delete(r.replayed, it.Key)
	}
	r.mu.Unlock()
	k.rt.saveItem(r.threadID, it)
}

func (k *runSink) Delta(key, field, text string) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	r := k.r
	r.mu.Lock()
	it := r.live[key]
	if it == nil {
		it = &agent.Item{Key: key, Kind: "assistant"}
		r.live[key] = it
	}
	switch field {
	case "output":
		if it.Tool != nil {
			it.Tool.Output += text
			if len(it.Tool.Output) > 200000 {
				it.Tool.Output = it.Tool.Output[len(it.Tool.Output)-200000:]
			}
		}
	default:
		it.Text += text
	}
	r.dirty[key] = true
	r.lastUsed = time.Now()
	if field != "output" && r.spoke(it.Kind) { // a command's output is not the agent
		defer k.rt.republish(r.threadID)
	}
	if r.replaying {
		r.replayed[key] = true
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	k.rt.toThread(r.threadID, sseEvent{Name: "delta", Data: map[string]string{"key": key, "field": field, "text": text}})
}

func (k *runSink) SessionID(id string) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	t, err := k.rt.s.store.GetThreadAny(k.rt.ctx, k.r.threadID)
	if err != nil || t.ProviderSessionID == id {
		return
	}
	t.ProviderSessionID = id
	_ = k.rt.s.store.UpdateThread(k.rt.ctx, t)
	k.rt.publishThread(t)
}

func (k *runSink) Context(c agent.Context) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	t, err := k.rt.s.store.GetThreadAny(k.rt.ctx, k.r.threadID)
	if err != nil {
		return
	}
	if c.Tokens > 0 {
		t.Usage.ContextTokens = c.Tokens
	}
	if c.Window > 0 {
		t.Usage.ContextWindow = c.Window
	}
	if c.Cached {
		t.Usage.CacheAt, t.Usage.CacheModel = store.Now(), t.Model
	}
	if c.CacheTTL > 0 {
		t.Usage.CacheTTL = c.CacheTTL
	}
	_ = k.rt.s.store.UpdateThread(k.rt.ctx, t)
	k.rt.publishThread(t)
}

// provLimits are one provider's plan limit windows.
type provLimits struct {
	Provider  string         `json:"provider,omitempty"`
	AccountID int64          `json:"account_id"`
	Label     string         `json:"label,omitempty"` // the account's name (filled in per snapshot)
	Windows   []agent.Window `json:"windows"`
	Note      string         `json:"note,omitempty"`
	Resets    *agent.Resets  `json:"resets,omitempty"` // Codex free resets
	UpdatedAt string         `json:"updated_at"`
	Error     string         `json:"error,omitempty"`
	// Who the login is signed in as (kept with the limits so the merge
	// below survives a restart). Ident never leaves the server.
	Email string `json:"email,omitempty"`
	Org   string `json:"org,omitempty"`
	Plan  string `json:"plan,omitempty"`
	Ident string `json:"ident,omitempty"`
	// Filled in per snapshot: this login is also the server's own login, and
	// the limits keys of the other logins folded into this one (same account).
	ServerLogin bool     `json:"server_login,omitempty"`
	Aliases     []string `json:"aliases,omitempty"`
	HostID      int64    `json:"host_id,omitempty"`   // a login on another machine (Label names it)
	Also        []string `json:"also,omitempty"`      // names of the other logins folded in (not the server's own)
	AlsoHost    []bool   `json:"also_host,omitempty"` // per Also: a login on another machine ("name · folder"), not a named account
	// Several named accounts turned out to be one account (almost always a
	// sign-in with the wrong account): their names, to warn about it.
	SameAccount []string `json:"same_account,omitempty"`
	// The card is named after the account (email or org), not one login:
	// it stands for several named ones, or only for other machines' logins.
	ByAccount bool `json:"by_account,omitempty"`
	// Group names the account (the same for every login on it, without
	// saying who it is), for the person's own name for it.
	Group string `json:"group,omitempty"`
}

// limitsGroup is an account's id for the web app: stable, not its email.
func limitsGroup(ident string) string {
	if ident == "" {
		return ""
	}
	h := sha256.Sum256([]byte("pocket-ai limits group|" + ident))
	return "g" + hex.EncodeToString(h[:8])
}

// Limits merges what a running CLI reports (it only reports the windows of
// the model in use) into the full picture by window id.
func (k *runSink) Limits(provider string, w []agent.Window) {
	key := limitsKey(provider, k.r.account)
	if k.r.host != 0 {
		key = hostLimitsKey(provider, k.r.host, k.r.hostHome) // that machine's own login
	}
	if k.r.login != "" {
		key = k.r.login // an adopted CLI still on the login the thread left
	}
	k.rt.setLimits(key, w, nil, false, "")
}

// limitsKey names the limits of one login: "claude", "codex" for the
// server's own, "claude:3" for account 3.
func limitsKey(provider string, account int64) string {
	if account == 0 {
		return provider
	}
	return provider + ":" + strconv.FormatInt(account, 10)
}

// hostLimitsKey names the limits of a login on another machine: "claude@2"
// for its default, "claude@2+claude-max" for ~/.claude-max there.
func hostLimitsKey(provider string, host int64, dir string) string {
	k := provider + "@" + strconv.FormatInt(host, 10)
	if dir != "" {
		k += "+" + agent.HomeLabel(dir)
	}
	return k
}

// limitsKeyParts splits a limits key: account > 0 for a named login here,
// host > 0 for another machine's (folder is its login folder's label).
func limitsKeyParts(k string) (provider string, account, host int64, folder string) {
	if i := strings.IndexByte(k, '@'); i > 0 {
		rest := k[i+1:]
		if j := strings.IndexByte(rest, '+'); j >= 0 {
			rest, folder = rest[:j], rest[j+1:]
		}
		host, _ = strconv.ParseInt(rest, 10, 64)
		return k[:i], 0, host, folder
	}
	if i := strings.IndexByte(k, ':'); i > 0 {
		account, _ = strconv.ParseInt(k[i+1:], 10, 64)
		return k[:i], account, 0, ""
	}
	return k, 0, 0, ""
}

// limitsRank: the server's own login, then named logins, then other machines'.
func limitsRank(k string) int {
	switch _, account, host, _ := limitsKeyParts(k); {
	case account > 0:
		return 1
	case host > 0:
		return 2
	}
	return 0
}

// limitReached reports a limit of the login that is used up: full and not
// yet reset (a reset time in the past means the reading is old).
func (rt *engine) limitReached(key string) (agent.Window, bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	cur := rt.limits[key]
	if cur == nil {
		return agent.Window{}, false
	}
	for _, w := range cur.Windows {
		if w.Used < 0.999 {
			continue
		}
		if at, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && !at.After(time.Now()) {
			continue
		}
		return w, true
	}
	return agent.Window{}, false
}

// setLimits stores windows: replace=true for a full read, otherwise merge.
func (rt *engine) setLimits(provider string, w []agent.Window, note *string, replace bool, errMsg string) {
	rt.mu.Lock()
	cur := rt.limits[provider]
	if cur == nil {
		cur = &provLimits{}
		rt.limits[provider] = cur
	}
	switch {
	case errMsg != "":
		cur.Error = errMsg
	case replace:
		cur.Windows, cur.Error = w, ""
	default:
		for _, nw := range w {
			found := false
			for i := range cur.Windows {
				if cur.Windows[i].ID == nw.ID || cur.Windows[i].ID == "" && cur.Windows[i].Name == nw.Name {
					cur.Windows[i], found = nw, true
					break
				}
			}
			if !found {
				cur.Windows = append(cur.Windows, nw)
			}
		}
	}
	if note != nil {
		cur.Note = *note
	}
	if errMsg == "" {
		cur.UpdatedAt = store.Now()
	}
	b, _ := json.Marshal(cur)
	rt.mu.Unlock()
	_ = rt.s.store.SetBoxSetting(rt.ctx, "limits."+provider, string(b))
	rt.publishLimits()
}

// publishLimits sends every connected person the limits of the logins they
// may use.
func (rt *engine) publishLimits() {
	rt.mu.Lock()
	uids := make([]int64, 0, len(rt.userSubs))
	for uid := range rt.userSubs {
		uids = append(uids, uid)
	}
	rt.mu.Unlock()
	for _, uid := range uids {
		snap := rt.limitsSnapshot(uid)
		rt.mu.Lock()
		for ch := range rt.userSubs[uid] {
			deliver(ch, sseEvent{Name: "limits", Data: snap})
		}
		rt.mu.Unlock()
	}
}

// dropLimits forgets the limits of a removed account.
func (rt *engine) dropLimits(key string) {
	rt.mu.Lock()
	delete(rt.limits, key)
	rt.mu.Unlock()
	_ = rt.s.store.SetBoxSetting(rt.ctx, "limits."+key, "")
	rt.publishLimits()
}

// refreshLimitsNow reads the limits again right away (a new login).
func (rt *engine) refreshLimitsNow() {
	rt.mu.Lock()
	rt.limitsAt = time.Time{}
	rt.mu.Unlock()
	rt.refreshLimits(false)
}

// publishAccounts tells the web apps that the list of logins changed.
func (rt *engine) publishAccounts() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, subs := range rt.userSubs {
		for ch := range subs {
			deliver(ch, sseEvent{Name: "accounts", Data: map[string]any{}})
		}
	}
}

func (rt *engine) publishHosts() {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, subs := range rt.userSubs {
		for ch := range subs {
			deliver(ch, sseEvent{Name: "hosts", Data: map[string]any{}})
		}
	}
}

// stopHost stops every process running on a host (it is being removed).
func (rt *engine) stopHost(id int64) {
	rt.mu.Lock()
	var ids []string
	for tid, r := range rt.runs {
		if r.host == id {
			ids = append(ids, tid)
		}
	}
	rt.mu.Unlock()
	for _, tid := range ids {
		rt.stop(tid)
	}
}

// stopAccount stops the idle processes of an account (signed out, removed);
// busy ones restart on their next turn.
func (rt *engine) stopAccount(id int64) {
	rt.stopWhere(func(r *run) bool { return r.account == id })
}

// stopServerLogin is stopAccount for the server's own login of one CLI
// (account 0 also stands for the other CLI and the other machines' logins).
func (rt *engine) stopServerLogin(provider string) {
	rt.stopWhere(func(r *run) bool { return r.account == 0 && r.host == 0 && r.provider == provider })
}

// stopProvider ends the idle conversations of one agent (an ACP agent's keys
// or sign-in changed; busy ones end after their turn).
func (rt *engine) stopProvider(provider string) {
	rt.stopWhere(func(r *run) bool { return r.provider == provider })
}

func (rt *engine) stopWhere(match func(*run) bool) {
	rt.mu.Lock()
	var ids []string
	for tid, r := range rt.runs {
		if match(r) {
			r.mu.Lock()
			busy := r.running || len(r.pending) > 0 || len(r.queue) > 0
			r.stale = r.stale || busy
			r.mu.Unlock()
			if !busy {
				ids = append(ids, tid)
			}
		}
	}
	rt.mu.Unlock()
	for _, tid := range ids {
		rt.stop(tid)
	}
}

// restart ends a thread's process so the next message resumes the same
// session in a new one: MCP servers and connectors connect again, signed in
// to whatever account they use now (the CLI reads them only at start). A busy
// process restarts once its turn is over. Returns "now", "after-turn", or ""
// when no process runs (the next message starts a fresh one anyway).
func (rt *engine) restart(threadID string) string {
	r := rt.get(threadID)
	if r == nil {
		return ""
	}
	r.mu.Lock()
	busy := r.running || len(r.pending) > 0 || len(r.queue) > 0
	r.stale = r.stale || busy
	r.mu.Unlock()
	if busy {
		return "after-turn"
	}
	rt.stop(threadID)
	return "now"
}

// refreshLimits reads the full plan limits from both CLIs (at most every
// minute); wait=false runs it in the background.
func (rt *engine) refreshLimits(wait bool) {
	run := func() {
		if !rt.limitsMu.TryLock() {
			return
		}
		defer rt.limitsMu.Unlock()
		rt.mu.Lock()
		fresh := time.Since(rt.limitsAt) < time.Minute
		rt.mu.Unlock()
		if fresh {
			return
		}
		// a far-away machine: who its logins are (one ssh round), then the limits
		ctx, cancel := context.WithTimeout(rt.ctx, 100*time.Second)
		defer cancel()
		type login struct {
			provider string
			id       int64
			home     string
			env      []string
			key      string
			st       acctStatus
			remote   *agent.Remote // a login on another machine (its status comes with hostLogins)
			bin      string
			dir      string // an ACP agent's login folder ("" = its default)
		}
		logins := []*login{{provider: "claude", home: rt.s.defaultHome("claude")}, {provider: "codex", home: rt.s.defaultHome("codex")}}
		if list, err := rt.s.store.ListAccounts(ctx); err == nil {
			for _, a := range list {
				logins = append(logins, &login{provider: a.Provider, id: a.ID, home: a.Home, env: agent.AccountEnv(a.Provider, a.Home)})
			}
		}
		// Antigravity CLI, once installed here: its default login and the others
		for _, ag := range agent.ACPAgents {
			if _, err := exec.LookPath(ag.Command()); !ag.Logins || err != nil {
				continue
			}
			logins = append(logins, &login{provider: ag.ID, home: ag.LoginHome("")})
			if list, err := rt.s.store.ListAgentAccounts(ctx); err == nil {
				for _, a := range list {
					if a.Provider == ag.ID {
						logins = append(logins, &login{provider: a.Provider, id: a.ID, home: a.Home, dir: a.Home})
					}
				}
			}
		}
		// Who each login is first (cached 10 minutes; the refresh button asks
		// again), so logins signed in to the same account are read once.
		var wg sync.WaitGroup
		for _, l := range logins {
			l.key = limitsKey(l.provider, l.id)
			if l.id != 0 && !rt.s.signedIn(l.provider, l.id) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				l.st = rt.s.accountStatus(ctx, l.provider, l.id, l.home, wait)
			}()
		}
		// Other machines' logins that are signed in, of machines that answered
		// their last check (one that is down would hold everything up).
		var hostMu sync.Mutex
		if hosts, err := rt.s.store.ListHosts(ctx); err == nil {
			for _, h := range hosts {
				if !h.Info.OK {
					continue
				}
				rt.s.fillHost(ctx, h)
				wg.Add(1)
				go func() {
					defer wg.Done()
					for _, v := range rt.s.hostLogins(ctx, h, wait) {
						key := hostLimitsKey(v.Provider, h.ID, v.Dir)
						if !v.SignedIn {
							rt.mu.Lock()
							_, known := rt.limits[key]
							rt.mu.Unlock()
							if known && (v.Error == "" || v.Missing) {
								rt.dropLimits(key) // signed out or not there: nothing to show
							}
							continue // could not ask: keep what is known
						}
						hostMu.Lock()
						logins = append(logins, &login{provider: v.Provider, key: key, st: v.acctStatus, remote: remoteOf(h),
							bin: hostBin(h, v.Provider), env: agent.HomeEnv(v.Provider, v.Dir), dir: v.Dir})
						hostMu.Unlock()
					}
				}()
			}
		}
		wg.Wait()
		groups := map[string][]*login{}
		var order []string
		for _, l := range logins {
			if agent.IsACP(l.provider) && !l.st.SignedIn {
				rt.mu.Lock()
				_, known := rt.limits[l.key]
				rt.mu.Unlock()
				if known {
					rt.dropLimits(l.key) // signed out: nothing to show
				}
				continue
			}
			if l.id != 0 && !rt.s.signedIn(l.provider, l.id) {
				rt.setWho(l.key, acctStatus{})
				rt.setLimits(l.key, nil, nil, false, "Not signed in")
				continue
			}
			rt.setWho(l.key, l.st)
			g := l.st.ident
			if g == "" {
				g = "key|" + l.key // unknown: read it on its own
			}
			if groups[g] == nil {
				order = append(order, g)
			}
			groups[g] = append(groups[g], l)
		}
		for _, g := range order {
			ls := groups[g]
			l := ls[0]
			set := func(w []agent.Window, note *string, resets *agent.Resets, err error) {
				for _, x := range ls {
					if err != nil {
						rt.s.log.Debug(x.provider+" limits", "account", x.id, "err", err)
						rt.setLimits(x.key, nil, nil, false, err.Error())
						continue
					}
					if x.provider == "codex" {
						rt.mu.Lock() // before setLimits, which sends the update
						if rt.limits[x.key] == nil {
							rt.limits[x.key] = &provLimits{}
						}
						rt.limits[x.key].Resets = resets
						rt.mu.Unlock()
					}
					rt.setLimits(x.key, w, note, true, "")
				}
			}
			wg.Add(1)
			if ag, ok := agent.ACPAgentByID(l.provider); ok {
				go func() {
					defer wg.Done()
					bin := ag.Command()
					if l.remote != nil {
						bin = l.bin
					}
					w, err := agent.AntigravityLimits(ctx, l.remote, bin, l.dir)
					none := ""
					set(w, &none, nil, err)
				}()
				continue
			}
			if l.provider == "claude" {
				if l.remote == nil && claudeRenewDue(claudeHome(l.home, l.id, rt.s.defaultHome("claude"))) {
					wg.Done() // reading the limits now would renew the login (claudeRenewDue): keep what is known
					continue
				}
				go func() {
					defer wg.Done()
					bin := rt.s.cfg.ClaudeBin
					if l.remote != nil {
						bin = l.bin
					}
					w, note, err := agent.ClaudeLimits(ctx, l.remote, bin, rt.s.cfg.Home, l.env)
					set(w, &note, nil, err)
				}()
				continue
			}
			go func() {
				defer wg.Done()
				bin := rt.s.cfg.CodexBin
				if l.remote != nil {
					bin = l.bin
				}
				w, resets, err := agent.CodexLimits(ctx, l.remote, bin, l.env)
				none := ""
				set(w, &none, resets, err)
			}()
		}
		wg.Wait()
		rt.mu.Lock()
		rt.limitsAt = time.Now()
		rt.mu.Unlock()
	}
	if wait {
		run()
	} else {
		go run()
	}
}

// setWho records who a login is signed in as (kept until it says otherwise:
// a failed check leaves the last known answer).
func (rt *engine) setWho(key string, st acctStatus) {
	if st.Error != "" {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	cur := rt.limits[key]
	if cur == nil {
		cur = &provLimits{}
		rt.limits[key] = cur
	}
	cur.Email, cur.Org, cur.Plan, cur.Ident = st.Email, st.Org, st.Plan, st.ident
}

// limitsStale reports whether the last full read is older than d, or a
// login was signed in again since (it may be a different account now).
func (rt *engine) limitsStale(d time.Duration) bool {
	rt.mu.Lock()
	at := rt.limitsAt
	rt.mu.Unlock()
	if time.Since(at) > d {
		return true
	}
	homes := rt.s.homes(rt.ctx)
	for _, h := range homes.Claude {
		if loginChanged("claude", h.Dir, at) {
			return true
		}
	}
	for _, h := range homes.Codex {
		if loginChanged("codex", h.Dir, at) {
			return true
		}
	}
	return false
}

// limitsSnapshot is the limits of the logins a person may use. Logins
// signed in to the same account share one set of limits, so they show once:
// under the named account (the server's own login folds into it), with the
// freshest numbers of any of them.
func (rt *engine) limitsSnapshot(uid int64) map[string]any {
	u, _ := rt.s.store.GetUser(rt.ctx, uid)
	type src struct {
		label string
		mine  bool // the person may see who it is signed in as
	}
	admin := u != nil && u.Role == "admin"
	srcs := map[string]src{}
	if rt.s.mayUseServerLogin(rt.ctx, u) {
		srcs["claude"], srcs["codex"] = src{"", admin}, src{"", admin}
		// Antigravity's logins here are the owner's alone
		srcs["antigravity"] = src{"", admin}
		if list, err := rt.s.store.ListAgentAccounts(rt.ctx); err == nil {
			for _, a := range list {
				srcs[limitsKey(a.Provider, a.ID)] = src{a.Label, admin}
			}
		}
	}
	if list, err := rt.s.store.ListAccounts(rt.ctx); err == nil {
		for _, a := range list {
			if rt.s.mayUseAccount(rt.ctx, u, a) {
				srcs[limitsKey(a.Provider, a.ID)] = src{a.Label, admin || (a.UserID != nil && u != nil && *a.UserID == u.ID)}
			}
		}
	}
	// the logins of the machines they may use (their own; see hostsFor)
	hosts := map[int64]src{}
	if list, err := rt.s.hostsFor(rt.ctx, u); err == nil {
		for _, h := range list {
			hosts[h.ID] = src{h.Name, admin || rt.s.hostUser(rt.ctx, h) == uid}
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	keys := make([]string, 0, len(rt.limits))
	for k := range rt.limits {
		if _, _, host, folder := limitsKeyParts(k); host > 0 {
			if h, ok := hosts[host]; ok {
				if folder != "" {
					h.label += " · " + folder
				}
				srcs[k] = h
			}
		}
		if _, ok := srcs[k]; ok {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return limitsLess(keys[i], keys[j]) })
	// The named account with the lowest id leads its group.
	lead := map[string]string{} // ident → key
	for _, k := range keys {
		id := rt.limits[k].Ident
		if id == "" {
			continue
		}
		if cur, ok := lead[id]; !ok || limitsRank(k) == 1 && limitsRank(cur) != 1 || limitsRank(cur) == 0 {
			lead[id] = k
		}
	}
	out := map[string]any{}
	for _, k := range keys {
		l := rt.limits[k]
		if l.Ident != "" && lead[l.Ident] != k {
			continue // folded into its group's lead below
		}
		cp := *l
		cp.Label, cp.Ident, cp.Group = srcs[k].label, "", limitsGroup(l.Ident)
		cp.Provider, cp.AccountID, cp.HostID, _ = limitsKeyParts(k)
		cp.ServerLogin = limitsRank(k) == 0
		mine := srcs[k].mine
		var named []string // the named accounts in this group
		if limitsRank(k) == 1 {
			named = append(named, cp.Label)
		}
		if l.Ident != "" {
			best := l
			for _, o := range keys {
				ol := rt.limits[o]
				if o == k || ol.Ident != l.Ident {
					continue
				}
				cp.Aliases = append(cp.Aliases, o)
				if limitsRank(o) == 0 {
					cp.ServerLogin = true
				} else if n := srcs[o].label; n != "" && !slices.Contains(cp.Also, n) {
					cp.Also, cp.AlsoHost = append(cp.Also, n), append(cp.AlsoHost, limitsRank(o) == 2)
				}
				if limitsRank(o) == 1 {
					named = append(named, srcs[o].label)
				}
				mine = mine || srcs[o].mine
				if len(ol.Windows) > 0 && (len(best.Windows) == 0 || ol.UpdatedAt > best.UpdatedAt) {
					best = ol
				}
			}
			cp.Windows, cp.Note, cp.Resets, cp.UpdatedAt, cp.Error = best.Windows, best.Note, best.Resets, best.UpdatedAt, best.Error
		}
		if !mine {
			cp.Email = ""
		}
		if len(named) > 1 {
			cp.SameAccount = named
		}
		// One login's name is wrong for a card that stands for several named
		// accounts (whichever has the lowest id would win) or only for other
		// machines' logins: name it after the account, all logins under Also.
		if acct := firstNonEmpty(cp.Email, cp.Org); acct != "" && (len(named) > 1 || cp.HostID > 0 && len(cp.Also) > 0) {
			cp.Also, cp.AlsoHost = append([]string{cp.Label}, cp.Also...), append([]bool{cp.HostID > 0}, cp.AlsoHost...)
			cp.Label, cp.ByAccount = acct, true
		}
		cp.Windows = append([]agent.Window(nil), cp.Windows...)
		out[k] = cp
	}
	return out
}

// limitsLess orders limits keys: server login first, then by account id,
// then other machines' by machine.
func limitsLess(a, b string) bool {
	if ra, rb := limitsRank(a), limitsRank(b); ra != rb {
		return ra < rb
	}
	pa, aa, ha, fa := limitsKeyParts(a)
	pb, ab, hb, fb := limitsKeyParts(b)
	switch {
	case pa != pb:
		return pa < pb
	case aa != ab:
		return aa < ab
	case ha != hb:
		return ha < hb
	}
	return fa < fb
}

func (k *runSink) Request(req agent.Request) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	r := k.r
	if st, err := k.rt.s.store.GetItem(k.rt.ctx, r.threadID, "req-"+req.ID); err == nil {
		var it agent.Item
		if json.Unmarshal(st.Data, &it) == nil && it.Request != nil && it.Request.Status != "" && it.Request.Status != "pending" && it.Request.Status != "expired" {
			return // answered already: the replay of a turn taken back asks again
		}
	}
	// approved after being away: the agent repeats the call (away.go)
	if !strings.HasPrefix(req.ID, "ask-") && k.approvedAgentRequest(req) {
		return
	}
	approver := r.userID
	if req.ForID != 0 {
		approver = req.ForID
	}
	away := k.rt.s.isAway(k.rt.ctxOrBackground(), approver)
	if away && req.Type != "plan" && !strings.HasPrefix(req.ID, "ask-") && k.deferAgentRequest(req, approver) {
		return
	}
	r.mu.Lock()
	r.pending[req.ID] = true
	r.lastUsed = time.Now()
	r.mu.Unlock()
	k.rt.saveItem(r.threadID, agent.Item{Key: "req-" + req.ID, Kind: "request", Request: &req})
	t := k.rt.setStatus(r.threadID, "waiting", "")
	if t == nil {
		return
	}
	if away {
		// a plan: in the summary when everything else is done
		k.rt.s.awayMark(approver)
		go k.rt.s.awayCheckDone(approver)
		return
	}
	what := "needs your OK"
	switch req.Type {
	case "question":
		what = "has a question"
	case "plan":
		what = "has a plan for you"
	}
	k.rt.s.publish(t.UserID, "ai.needs_input", t.ID, map[string]any{"thread_id": t.ID, "title": t.Title, "type": req.Type, "what": req.Title})
	k.rt.notify(t, "input", fmt.Sprintf("%s %s", providerName(t.Provider), what), oneLine(req.Title+"\n"+t.Title, 200))
}

func (k *runSink) Subagents(list []agent.Subagent) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	k.r.mu.Lock()
	k.r.subs = list
	k.r.lastUsed = time.Now()
	k.r.mu.Unlock()
	if len(list) == 0 {
		go k.rt.s.awayCheckDone(k.r.userID)
	}
	if t, err := k.rt.s.store.GetThreadAny(k.rt.ctx, k.r.threadID); err == nil {
		k.rt.publishThread(t)
	}
}

func (k *runSink) Tasks(list []agent.Task) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	k.r.mu.Lock()
	k.r.tasks = list
	k.r.lastUsed = time.Now() // the idle clock starts when the last one ends
	k.r.mu.Unlock()
	if len(list) == 0 {
		go k.rt.s.awayCheckDone(k.r.userID)
	}
	if t, err := k.rt.s.store.GetThreadAny(k.rt.ctx, k.r.threadID); err == nil {
		k.rt.publishThread(t)
	}
}

func (k *runSink) TurnStarted() {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	r := k.r
	r.mu.Lock()
	r.running = true
	r.said, r.saidKind, r.quiet = time.Now(), "", false
	r.mu.Unlock()
	k.rt.setStatus(r.threadID, "running", "")
}

func (k *runSink) TurnDone(ti agent.TurnInfo) {
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	r := k.r
	rt := k.rt
	if !ti.OK || ti.Interrupted {
		rt.s.pauseDeferredSource(rt.ctx, r.threadID, "The other chat failed or was stopped. Review it before sending this prompt.")
	}
	rt.flush(r)
	r.mu.Lock()
	r.running = false
	r.quiet = false
	r.turnCount++
	expired := make([]string, 0, len(r.pending))
	for id := range r.pending {
		expired = append(expired, id)
	}
	r.pending = map[string]bool{}
	// tools still "running" when the turn ends were cut off
	var cut []agent.Item
	for key, it := range r.live {
		if it.Kind == "tool" && it.Tool != nil && it.Tool.Status == "running" {
			c := *it
			tl := *it.Tool
			tl.Status = "error"
			if ti.Interrupted {
				tl.Status = "denied"
			}
			c.Tool = &tl
			cut = append(cut, c)
		} else if it.Text != "" {
			cut = append(cut, *it)
		}
		delete(r.live, key)
	}
	r.dirty = map[string]bool{}
	lastText := r.lastText
	stale := r.stale
	queuedN := len(r.queue)
	r.mu.Unlock()
	for _, it := range cut {
		rt.saveItem(r.threadID, it)
	}
	for _, id := range expired {
		if st, err := rt.s.store.GetItem(rt.ctx, r.threadID, "req-"+id); err == nil {
			var it agent.Item
			_ = json.Unmarshal(st.Data, &it)
			if it.Request != nil && it.Request.Status == "pending" {
				it.Request.Status = "expired"
				rt.saveItem(r.threadID, it)
			}
		}
	}
	// A held agent taken back replays its recent output, results this thread
	// recorded already among it (the same token counts): such a turn is not
	// counted, footed or announced again. Only in a replay: live turns always
	// count.
	r.mu.Lock()
	replaying := r.replaying
	r.mu.Unlock()
	dup := replaying && ti.InputTokens > 0 && rt.s.store.HasTurn(rt.ctx, r.threadID, ti.InputTokens, ti.OutputTokens, ti.CachedTokens)
	// Keyed by the CLI's turn id where there is one, so re-reading the session
	// later (follow.go) finds this footer instead of adding a second one.
	turnKey := "turn-" + uuid.NewString()[:8]
	if ti.ID != "" {
		turnKey = "turn-" + ti.ID
	}
	if !dup {
		rt.saveItem(r.threadID, agent.Item{Key: turnKey, Kind: "turn", Turn: &ti})
	}

	t, err := rt.s.store.GetThreadAny(rt.ctx, r.threadID)
	if err != nil {
		return
	}
	rt.endOffset(t) // the turn is on the timeline: never read its lines again
	if !dup {
		t.Usage.InputTokens += ti.InputTokens
		t.Usage.OutputTokens += ti.OutputTokens
		t.Usage.CachedTokens += ti.CachedTokens
		t.Usage.CostUSD += ti.CostUSD
		t.Usage.Turns++
	}
	if t.Provider == "claude" && ti.SessionCost > 0 {
		t.Usage.CLICost, t.Usage.CLISession = ti.SessionCost, t.ProviderSessionID
	}
	if lastText != "" {
		t.Preview = oneLine(lastText, 200)
	}
	t.Status, t.Error = "idle", ""
	if !ti.OK && !ti.Interrupted {
		t.Status, t.Error = "error", ti.Error
	}
	if !dup {
		viewing := rt.viewing(t)
		// a panel's participants answer the panel, which tells the person once
		t.CompletedUnread = ti.OK && !viewing && t.Source != "panel"
		if !viewing && t.Source != "panel" {
			t.Unread = true
		}
		t.ActivityAt = store.Now()
	}
	_ = rt.s.store.UpdateThread(rt.ctx, t)
	if !dup {
		_ = rt.s.store.AddTurn(rt.ctx, store.Turn{UserID: t.UserID, ThreadID: t.ID, Provider: t.Provider, Model: t.Model, OK: ti.OK,
			DurationMS: ti.DurationMS, InputTokens: ti.InputTokens, OutputTokens: ti.OutputTokens, CachedTokens: ti.CachedTokens, CostUSD: ti.CostUSD})
	}
	rt.publishThread(t)

	scheduled := !dup && ((t.Source == "schedule" && rt.s.scheduleFinished(t, ti, lastText)) || rt.s.workflowFinished(t, ti, lastText))
	// a conversation another agent started or messaged: its answer goes back
	// to that one (agent_tools.go), which tells the person, not this one
	reports := !dup && queuedN == 0 && rt.s.store.OwesReport(rt.ctx, t.ID)
	if reports {
		go rt.s.agentTurnDone(t.ID)
	}
	if !dup && !scheduled && queuedN == 0 {
		switch {
		case reports && ti.OK:
		case t.Source == "panel": // the panel reports, not each participant
		case !ti.OK && !ti.Interrupted:
			rt.notify(t, "failed", providerName(t.Provider)+" stopped with an error", oneLine(t.Title+"\n"+ti.Error, 200))
		case ti.OK && rt.s.isAway(rt.ctx, t.UserID):
			rt.s.awayTurnDone(t.UserID, t.ID) // in the summary when everything is done
		case ti.OK:
			rt.notify(t, "finished", providerName(t.Provider)+" finished", oneLine(firstNonEmpty(t.Preview, t.Title), 240))
		}
	}
	if queuedN == 0 {
		go rt.s.awayCheckDone(t.UserID)
	}
	if !dup {
		rt.s.publish(t.UserID, "ai.turn_finished", t.ID, map[string]any{"thread_id": t.ID, "title": t.Title, "ok": ti.OK,
			"provider": t.Provider, "cost_usd": ti.CostUSD, "duration_ms": ti.DurationMS})
	}

	if queuedN > 0 {
		// next() starts a turn and TurnStarted takes eventMu, which this event
		// still holds: send once it has been released.
		go rt.next(r)
		return
	}
	if stale {
		rt.stop(r.threadID)
	}
}

func (k *runSink) Exited(err error) {
	// its machine's link lets go of it; when Pocket AI is not stopping, the
	// CLI is gone too, and so is its route
	k.rt.s.links.untrackAgent(k.r.host, k.r.linkAgent, k.rt.ctx.Err() == nil)
	if !k.beginEvent() {
		return
	}
	defer k.r.eventMu.Unlock()
	rt := k.rt
	r := k.r
	// what our process wrote to the CLI's log is on the timeline already
	if t, e := rt.s.store.GetThreadAny(rt.ctx, r.threadID); e == nil {
		rt.endOffset(t)
	}
	rt.mu.Lock()
	if rt.runs[r.threadID] == r {
		delete(rt.runs, r.threadID)
	}
	rt.mu.Unlock()
	r.cancel()
	r.mu.Lock()
	busy := r.working() || len(r.pending) > 0
	q := r.queue
	r.queue = nil
	wasRemote := r.remote
	r.remote = false
	r.mu.Unlock()
	if rt.remoteWanted(r.threadID) && rt.ctx.Err() == nil {
		if wasRemote {
			rt.rcSet(r.threadID, func(st *rcState) { st.fails = 0 })
		}
		go rt.reviveRemote(r.threadID)
	}
	if t, e := rt.s.store.GetThreadAny(rt.ctx, r.threadID); err != nil && !busy && e == nil && t.Status != "running" && t.Status != "waiting" {
		// An idle agent's process ended (its machine's connection dropped,
		// the machine restarted): nothing was cut off and the next message
		// starts it again, so the conversation is not marked failed or
		// moved up. Otherwise every chat open on a machine that went away
		// would land in Needs you at once.
		rt.s.log.Info("idle agent exited", "thread", r.threadID, "err", err)
		rt.publishThread(t)
	} else if err != nil {
		rt.s.log.Warn("agent exited", "thread", r.threadID, "err", err)
		rt.s.pauseDeferredSource(rt.ctx, r.threadID, "The other chat lost its connection. Review it before sending this prompt.")
		// a turn cut off by the exit already shows this error in its footer
		if t, e := rt.s.store.GetThreadAny(rt.ctx, r.threadID); e != nil || t.Status != "error" || t.Error != err.Error() {
			rt.saveItem(r.threadID, agent.Item{Key: "exit-" + uuid.NewString()[:8], Kind: "notice", Level: "error", Text: err.Error()})
		}
		rt.setStatus(r.threadID, "error", err.Error())
	} else if t, e := rt.s.store.GetThreadAny(rt.ctx, r.threadID); e == nil && (t.Status == "running" || t.Status == "waiting") {
		rt.setStatus(r.threadID, "idle", "")
	} else if e == nil {
		rt.publishThread(t)
	}
	if len(q) == 0 {
		go rt.s.awayCheckDone(r.userID)
	}
	// Messages queued behind a process that died start a new one.
	if len(q) > 0 {
		if t, e := rt.s.store.GetThreadAny(rt.ctx, r.threadID); e == nil {
			for _, x := range q {
				if _, err := rt.send(t, x.key, x.in); err != nil {
					rt.s.log.Warn("resend queued message", "thread", t.ID, "err", err)
					break
				}
			}
		}
	}
}

// notify pushes a message to the thread's owner when they asked for that
// kind ("finished" | "input" | "failed") and are not looking at the thread.
func (rt *engine) notify(t *store.Thread, kind, title, body string) {
	// Native devices choose independently of the web/external-service policy.
	rt.s.notifyMobile(t.UserID, kind, title, body, t.ID)
	st, err := rt.s.store.GetSettings(rt.ctx, t.UserID)
	if err != nil {
		return
	}
	switch kind {
	case "finished":
		if !st.NotifyFinished {
			return
		}
	case "input":
		if !st.NotifyInput {
			return
		}
	case "failed":
		if !st.NotifyFailed {
			return
		}
	}
	if st.NotifyOnlyAway && rt.viewing(t) {
		return
	}
	rt.s.notifyUser(rt.ctx, t.UserID, kind, title, body, rt.s.threadURL(t.ID))
}

func providerName(p string) string {
	if p == "codex" {
		return "Codex"
	}
	if ag, ok := agent.ACPAgentByID(p); ok {
		return ag.Name
	}
	return "Claude"
}

func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// threadURL links to a thread in the web app.
// publicURL is an absolute link to a page of the app ("" without a base URL: the path).
func (s *Server) publicURL(path string) string { return s.cfg.BaseURL + path }

func (s *Server) threadURL(id string) string {
	if s.cfg.BaseURL == "" {
		return ""
	}
	return s.cfg.BaseURL + "/t/" + id
}

// publish sends an event to Pocket Core (if configured) with the owner's email.
func (s *Server) publish(uid int64, topic, subject string, payload map[string]any) {
	if !s.core.Configured() {
		return
	}
	if u, err := s.store.GetUser(s.rt.ctx, uid); err == nil {
		payload["user_email"] = u.Email
	}
	if err := s.core.Publish(s.rt.ctx, topic, subject, payload); err != nil && !errors.Is(err, context.Canceled) {
		s.log.Debug("pocket core: publish", "topic", topic, "err", err)
	}
}

// Resolve preferences at dispatch time, including queued turns, so a forgotten
// preference is never injected from an old in-memory queue snapshot.
// setTurnSender records whose message (item key) the turn now starting
// answers: the person in its by_id, else the owner.
func (rt *engine) setTurnSender(threadID, key string, owner int64) int64 {
	uid := owner
	if st, err := rt.s.store.GetItem(rt.ctxOrBackground(), threadID, key); err == nil {
		var it agent.Item
		if json.Unmarshal(st.Data, &it) == nil && it.ByID != 0 {
			uid = it.ByID
		}
	}
	rt.mu.Lock()
	rt.turnBy[threadID] = uid
	rt.mu.Unlock()
	return uid
}

// turnSender is whose message the running turn answers: Pocket tools use
// that person's apps.
func (rt *engine) turnSender(t *store.Thread) int64 {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if uid := rt.turnBy[t.ID]; uid != 0 {
		return uid
	}
	return t.UserID
}

// addTurnNote keeps something Pocket AI did on its own for the agent to
// hear with the next message.
func (rt *engine) addTurnNote(threadID, note string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.notes == nil {
		rt.notes = map[string]string{}
	}
	rt.notes[threadID] += note
}

func (rt *engine) takeTurnNote(threadID string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	n := rt.notes[threadID]
	delete(rt.notes, threadID)
	return n
}

// withMemory adds the sender's saved memory, but only the owner's: someone
// chatting in a shared thread doesn't get theirs pulled into it unasked.
func (rt *engine) withMemory(r *run, in agent.Input, sender int64) agent.Input {
	in.Text += rt.takeTurnNote(r.threadID)
	t, err := rt.s.store.GetThread(rt.ctx, r.userID, r.threadID)
	// panel participants already received their resolved material and should not
	// re-expand links or @mentions quoted inside material or other seats' answers
	if err != nil || t.Source != "panel" {
		in.Text += rt.s.appMentionNote(rt.ctxOrBackground(), sender, in.Text)
		in.Text += rt.s.panelRefNote(rt.ctxOrBackground(), sender, in.Text) // a linked panel: its current version (panel_versions.go)
	}
	if rt.s.isAway(rt.ctxOrBackground(), sender) {
		in.Text += awayNote
	}
	if err != nil || sender != r.userID {
		return in
	}
	in.Text += rt.s.memoryContext(rt.ctx, r.userID, t.NoMemory)
	return in
}

// forwardPorts reads the tools forward ("127.0.0.1:R:127.0.0.1:L"): the
// port there and the endpoint here.
func forwardPorts(forwards []string) (int, string) {
	for _, f := range forwards {
		p := strings.Split(f, ":")
		if len(p) != 4 {
			continue
		}
		if port, err := strconv.Atoi(p[1]); err == nil {
			return port, p[2] + ":" + p[3]
		}
	}
	return 0, ""
}

// catchUpPriority ranks r's stream when it catches up after its machine's
// link came back: someone looking at it, then a turn running, then idle.
func (rt *engine) catchUpPriority(r *run) func() relay.Priority {
	return func() relay.Priority {
		rt.mu.Lock()
		viewed := len(rt.watchers[r.threadID]) > 0
		rt.mu.Unlock()
		if viewed {
			return relay.Viewed
		}
		r.mu.Lock()
		busy := r.working()
		r.mu.Unlock()
		if busy {
			return relay.Busy
		}
		return relay.Idle
	}
}

// remotePocketTools moves a conversation's Pocket tool connection to another
// machine: a port on its loopback is forwarded over the agent's ssh
// connection to the tool endpoint here, and the CLI there gets the config
// itself (it has no file of ours).
func remotePocketTools(o *agent.Options, pin *holdMeta) error {
	raw, err := os.ReadFile(o.MCPConfig)
	if err != nil {
		return err
	}
	var config struct {
		Servers map[string]map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		return err
	}
	pocket := config.Servers["pocket"]
	u, err := url.Parse(fmt.Sprint(pocket["url"]))
	if pocket == nil || err != nil || u.Hostname() != "127.0.0.1" || u.Port() == "" {
		return errors.New("no local Pocket tool endpoint")
	}
	remote := 20000 + mathrand.IntN(40000)
	if pin != nil && pin.Port > 0 {
		remote = pin.Port // the adopted CLI was started with it
	}
	o.Remote.Forwards = append(o.Remote.Forwards, fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%s", remote, u.Port()))
	u.Host = fmt.Sprintf("127.0.0.1:%d", remote)
	pocket["url"] = u.String()
	out, err := json.Marshal(config)
	if err != nil {
		return err
	}
	o.MCPConfig = string(out)
	return nil
}
