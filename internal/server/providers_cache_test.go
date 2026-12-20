package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
)

// slowProbeClaude makes asking the CLIs take a while, like the real ones do.
func slowProbeClaude(t *testing.T, s *Server, root string) {
	t.Helper()
	bin := filepath.Join(root, "slow-claude")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = --version ] || exit 0\nsleep 1\necho '9.9.9 (Claude Code)'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.cfg.ClaudeBin = bin
}

func plantProviders(s *Server, age time.Duration) {
	s.provMu.Lock()
	s.provList = []agent.Provider{{ID: "claude", Name: "Claude Code", Available: true, Version: "old"}}
	s.provAt = time.Now().Add(-age)
	s.provMu.Unlock()
}

func providerVersion(list []agent.Provider, id string) string {
	for _, p := range list {
		if p.ID == id {
			return p.Version
		}
	}
	return ""
}

// A list that got old is handed out at once and asked again behind the
// caller's back: starting a conversation never waits for the CLIs.
func TestOldProviderListDoesNotWait(t *testing.T) {
	s, _, root := testServer(t)
	slowProbeClaude(t, s, root)
	plantProviders(s, provFresh+time.Minute)

	start := time.Now()
	list := s.providers(context.Background(), false)
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Fatalf("an old list made the caller wait %v", took)
	}
	if v := providerVersion(list, "claude"); v != "old" {
		t.Fatalf("got version %q, want the list at hand", v)
	}
	s.provMu.Lock()
	run := s.provRun
	s.provMu.Unlock()
	if run == nil {
		t.Fatal("the old list was not asked again")
	}
	<-run
	if v := providerVersion(s.providers(context.Background(), false), "claude"); v != "9.9.9" {
		t.Fatalf("after asking again the version is %q, want 9.9.9", v)
	}
	// a fresh list asks nobody
	s.provMu.Lock()
	run = s.provRun
	s.provMu.Unlock()
	if run != nil {
		t.Fatal("a fresh list was asked again")
	}
}

// refresh and a forgotten list wait for what the CLIs say now, also when an
// answer asked earlier is still on its way.
func TestProviderRefreshWaits(t *testing.T) {
	s, _, root := testServer(t)
	slowProbeClaude(t, s, root)
	plantProviders(s, provFresh+time.Minute)
	s.providers(context.Background(), false) // asking starts in the background

	if v := providerVersion(s.providers(context.Background(), true), "claude"); v != "9.9.9" {
		t.Fatalf("refresh answered version %q, want 9.9.9", v)
	}
	plantProviders(s, 0)
	s.forgetProviders()
	if v := providerVersion(s.providers(context.Background(), false), "claude"); v != "9.9.9" {
		t.Fatalf("a forgotten list answered version %q, want 9.9.9", v)
	}
}

// The last answer is there again after a restart, before the CLIs are asked.
func TestProviderListSurvivesRestart(t *testing.T) {
	s, _, _ := testServer(t)
	list := make([]agent.Provider, 2+len(agent.ACPAgents))
	list[0] = agent.Provider{ID: "claude", Name: "Claude Code", Available: true, Version: "kept"}
	s.saveProviders(list)

	s.provMu.Lock()
	s.provList, s.provAt = nil, time.Time{}
	s.provMu.Unlock()
	s.loadProviders()
	s.provMu.Lock()
	got, at := s.provList, s.provAt
	s.provMu.Unlock()
	if providerVersion(got, "claude") != "kept" || at.IsZero() {
		t.Fatalf("the saved list did not come back: %+v at %v", got, at)
	}

	// a list for another set of agents is not taken
	if err := os.WriteFile(s.providersFile(), []byte(`{"at":"2026-01-01T00:00:00Z","list":[{"id":"claude"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.provMu.Lock()
	s.provList = nil
	s.provMu.Unlock()
	s.loadProviders()
	s.provMu.Lock()
	got = s.provList
	s.provMu.Unlock()
	if got != nil {
		t.Fatalf("a list of another shape was taken: %+v", got)
	}
}
