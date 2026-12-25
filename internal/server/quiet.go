package server

import (
	"sort"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
)

// A quiet turn. Antigravity (and any ACP agent that runs commands in the
// background) keeps its turn open for as long as a command it started is
// running: it writes its answer, then sits until a watcher or a build comes
// back, which can be half an hour, and picks up by itself when it does. The
// turn is really open (a message sent now stops it), so the thread stays
// "running", but a spinner for all that time reads as an agent that never
// finishes. Such a turn is marked quiet instead: the lists show the calm
// background mark and name the commands it waits for.
//
// It is quiet when the last thing the agent itself produced was a message,
// nothing of its own came for quietAfter, and a tool call is still running.
// Thinking or a new tool call as the last thing means it is at work (a model
// call, a command it waits for in the foreground), however long that takes.

// quietAfter is how long the agent has to say nothing after its message.
var quietAfter = 30 * time.Second

// spoke notes that the agent produced something of its own now, and reports
// whether that ended a quiet stretch (the thread is then published again).
// Callers hold r.mu.
func (r *run) spoke(kind string) bool {
	r.said, r.saidKind = time.Now(), kind
	was := r.quiet
	r.quiet = false
	return was
}

// quietNow: the turn is open and only waits for its commands. Callers hold r.mu.
func (r *run) quietNow(now time.Time) bool {
	if !r.running || r.replaying || len(r.pending) > 0 || !agent.IsACP(r.provider) ||
		r.saidKind != "assistant" || now.Sub(r.said) < quietAfter {
		return false
	}
	for _, it := range r.live {
		if it.Kind == "tool" && it.Tool != nil && it.Tool.Status == "running" {
			return true
		}
	}
	return false
}

// waitingOn lists the tool calls a quiet turn waits for, as background work.
// Callers hold r.mu.
func (r *run) waitingOn() []agent.Task {
	var out []agent.Task
	since := r.said.UTC().Format(time.RFC3339Nano)
	for key, it := range r.live {
		if it.Kind != "tool" || it.Tool == nil || it.Tool.Status != "running" {
			continue
		}
		out = append(out, agent.Task{ID: key, Kind: "shell", Description: oneLine(firstNonEmpty(it.Tool.Title, it.Tool.Name, "A command"), 120), StartedAt: since})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// checkQuiet turns a run's quiet mark on or off as its state says (every two
// seconds, from the flusher) and tells the lists when it changed.
func (rt *engine) checkQuiet(r *run) {
	r.mu.Lock()
	now := r.quietNow(time.Now())
	changed := now != r.quiet && !r.retired
	if changed {
		r.quiet = now
	}
	waits := len(r.waitingOn())
	r.mu.Unlock()
	if changed {
		if now {
			rt.s.log.Info("turn quiet: answered, waiting for its commands", "thread", r.threadID, "commands", waits)
		}
		rt.republish(r.threadID)
	}
}

// republish sends a thread's current state to its viewers and lists again.
func (rt *engine) republish(threadID string) {
	if t, err := rt.s.store.GetThreadAny(rt.ctx, threadID); err == nil {
		rt.publishThread(t)
	}
}
