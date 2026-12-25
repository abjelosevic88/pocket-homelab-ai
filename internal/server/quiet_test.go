package server

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// An Antigravity turn that has answered and only waits for a watcher it
// started is shown as quiet (with the command it waits for), and as working
// again the moment the agent goes on.
func TestQuietTurnWaitingForItsCommands(t *testing.T) {
	old := quietAfter
	quietAfter = 0
	t.Cleanup(func() { quietAfter = old })
	s, _, th, r, _ := queueFixture(t)
	r.provider = "antigravity"
	sink := &runSink{rt: s.rt, r: r}
	state := func() *store.Thread {
		t.Helper()
		s.rt.checkQuiet(r)
		got, err := s.store.GetThreadAny(context.Background(), th.ID)
		if err != nil {
			t.Fatal(err)
		}
		return s.rt.decorate(got)
	}
	watcher := func(status string) agent.Item {
		return agent.Item{Key: "tc-1", Kind: "tool", Tool: &agent.Tool{Name: "Shell", Title: "paseo wait 6ef31626", Kind: "bash", Status: status}}
	}

	sink.TurnStarted()
	sink.Item(agent.Item{Key: "t-1", Kind: "thinking"})
	sink.Delta("t-1", "text", "Checking the agents.")
	sink.Item(watcher("running"))
	if got := state(); got.Quiet || got.Status != "running" {
		t.Fatalf("a command the agent just started: quiet=%v status=%s", got.Quiet, got.Status)
	}
	sink.Delta("a-1", "text", "Bottom line: all four agents are moving.")
	got := state()
	tasks, _ := got.Background.([]agent.Task)
	if !got.Quiet || got.Status != "running" || len(tasks) != 1 || tasks[0].Description != "paseo wait 6ef31626" {
		t.Fatalf("answered and waiting for its watcher: quiet=%v status=%s background=%+v", got.Quiet, got.Status, got.Background)
	}
	// what the watcher prints is not the agent
	sink.Delta("tc-1", "output", "still waiting\n")
	if !state().Quiet {
		t.Fatal("a command's output ended the quiet stretch")
	}
	// the agent picks up: working again at once, without waiting for the next check
	sink.Item(agent.Item{Key: "t-2", Kind: "thinking"})
	r.mu.Lock()
	quiet := r.quiet
	r.mu.Unlock()
	if quiet {
		t.Fatal("the agent thinking again left the turn quiet")
	}
	if state().Quiet {
		t.Fatal("thinking counts as quiet")
	}
	// a second answer, then the watcher ends: nothing left to wait for
	sink.Delta("a-2", "text", "One more milestone in.")
	if !state().Quiet {
		t.Fatal("a second answer with the watcher still running is not quiet")
	}
	sink.Item(watcher("done"))
	if state().Quiet {
		t.Fatal("quiet with no command left running")
	}
	sink.Item(watcher("running"))
	sink.Delta("a-3", "text", "Waiting again.")
	if !state().Quiet {
		t.Fatal("not quiet before the turn ended")
	}
	sink.TurnDone(agent.TurnInfo{OK: true})
	if got := state(); got.Quiet || got.Status != "idle" || got.Background != nil {
		t.Fatalf("after the turn: quiet=%v status=%s background=%+v", got.Quiet, got.Status, got.Background)
	}
}

// Only after quietAfter, only for ACP agents, and never while a request waits
// for the person.
func TestQuietTurnLimits(t *testing.T) {
	s, _, _, r, _ := queueFixture(t)
	sink := &runSink{rt: s.rt, r: r}
	answer := func() {
		sink.TurnStarted()
		sink.Item(agent.Item{Key: "tc-1", Kind: "tool", Tool: &agent.Tool{Name: "Shell", Title: "sleep 600", Kind: "bash", Status: "running"}})
		sink.Delta("a-1", "text", "Started it.")
	}
	quiet := func(at time.Time) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.quietNow(at)
	}
	later := time.Now().Add(quietAfter + time.Second)

	r.provider = "claude"
	answer()
	if quiet(later) {
		t.Fatal("a Claude turn was marked quiet")
	}
	r.provider = "antigravity"
	answer()
	if quiet(time.Now().Add(quietAfter / 2)) {
		t.Fatal("quiet before quietAfter")
	}
	if !quiet(later) {
		t.Fatal("not quiet after quietAfter")
	}
	r.mu.Lock()
	r.pending["ask-1"] = true
	r.mu.Unlock()
	if quiet(later) {
		t.Fatal("quiet while a request waits for the person")
	}
}

// Text that streams in is kept whole and under its own kind while the turn
// runs: that copy is what opening the conversation mid-turn shows.
func TestStreamingTextKeptWholeMidTurn(t *testing.T) {
	s, _, th, r, _ := queueFixture(t)
	r.provider = "antigravity"
	sink := &runSink{rt: s.rt, r: r}
	sink.TurnStarted()
	sink.Item(agent.Item{Key: "t-1", Kind: "thinking"})
	sink.Delta("t-1", "text", "Let me ")
	sink.Delta("t-1", "text", "look.")
	sink.Item(agent.Item{Key: "a-1", Kind: "assistant"})
	sink.Delta("a-1", "text", "**Bottom line:** the plan is saved ")
	sink.Delta("a-1", "text", "and one agent is working.")
	s.rt.flush(r)
	for key, want := range map[string][2]string{"t-1": {"thinking", "Let me look."}, "a-1": {"assistant", "**Bottom line:** the plan is saved and one agent is working."}} {
		st, err := s.store.GetItem(context.Background(), th.ID, key)
		if err != nil {
			t.Fatal(err)
		}
		var it agent.Item
		if err := json.Unmarshal(st.Data, &it); err != nil {
			t.Fatal(err)
		}
		if st.Kind != want[0] || it.Text != want[1] {
			t.Fatalf("%s kept as %s %q", key, st.Kind, it.Text)
		}
	}
}
