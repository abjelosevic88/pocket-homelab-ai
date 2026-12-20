package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
)

// The agents of this server with their models, modes and speeds. Asking the
// CLIs takes seconds (every one is started once), so nobody who only needs
// the list waits for that: a list that got old is asked again in the
// background while the old one is still handed out, and the last answer is
// kept on disk for the first requests after a restart.

// provFresh is how long an answer is used before the CLIs are asked again.
const provFresh = 30 * time.Minute

// providers is the list. Only refresh (the caller needs what the CLIs say
// now: after an update, a sign-in, the Refresh button) and a server that has
// no list at all wait for the CLIs.
func (s *Server) providers(_ context.Context, refresh bool) []agent.Provider {
	for {
		s.provMu.Lock()
		if refresh {
			s.provGen++ // an answer already on its way was asked too early
		}
		if list := s.provList; list != nil && !refresh {
			if time.Since(s.provAt) >= provFresh {
				s.askProvidersLocked()
			}
			s.provMu.Unlock()
			return list
		}
		wait := s.askProvidersLocked()
		s.provMu.Unlock()
		<-wait
		refresh = false
	}
}

// askProvidersLocked starts asking the CLIs unless that runs already, and
// returns what closes when the answer is in (s.provMu is held).
func (s *Server) askProvidersLocked() chan struct{} {
	if s.provRun != nil {
		return s.provRun
	}
	run := make(chan struct{})
	s.provRun = run
	go func() {
		for {
			s.provMu.Lock()
			gen := s.provGen
			s.provMu.Unlock()
			bins := s.cliTargets()
			list := s.askProviders()
			s.provMu.Lock()
			if s.provGen != gen {
				// something changed meanwhile (a sign-in, an update): ask again
				s.provMu.Unlock()
				continue
			}
			s.provList, s.provAt, s.provBins, s.provRun = list, time.Now(), bins, nil
			s.provMu.Unlock()
			s.saveProviders(list)
			close(run)
			return
		}
	}()
	return run
}

// askProviders probes every CLI of this server at once.
func (s *Server) askProviders() []agent.Provider {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	out := make([]agent.Provider, 2+len(agent.ACPAgents))
	done := make(chan struct{}, len(out))
	go func() { out[0] = agent.ProbeClaude(ctx, s.cfg.ClaudeBin, s.cfg.Home, nil); done <- struct{}{} }()
	go func() { out[1] = agent.ProbeCodex(ctx, s.cfg.CodexBin, s.cfg.Home, nil); done <- struct{}{} }()
	s.probeACP(ctx, out, 2, done)
	for range out {
		<-done
	}
	for i := range out { // a CLI that is missing still answers with lists, not null
		if out[i].Models == nil {
			out[i].Models = []agent.Model{}
		}
		if out[i].Efforts == nil {
			out[i].Efforts = []string{}
		}
		if out[i].Modes == nil {
			out[i].Modes = []agent.Mode{}
		}
		if out[i].Speeds == nil {
			out[i].Speeds = []agent.Speed{}
		}
	}
	return out
}

// forgetProviders makes the next provider list ask the CLIs again (and wait
// for them: what changed is what the caller wants to see).
func (s *Server) forgetProviders() {
	s.provMu.Lock()
	s.provGen++
	s.provList = nil
	s.provMu.Unlock()
}

// providersFile keeps the last answer across restarts.
func (s *Server) providersFile() string {
	return filepath.Join(s.cfg.DataDir, "providers.json")
}

type savedProviders struct {
	At   time.Time        `json:"at"`
	List []agent.Provider `json:"list"`
}

func (s *Server) saveProviders(list []agent.Provider) {
	if s.cfg.DataDir == "" {
		return
	}
	if b, err := json.Marshal(savedProviders{At: time.Now().UTC(), List: list}); err == nil {
		_ = writeFileAtomic(s.providersFile(), b, 0o600)
	}
}

// loadProviders takes the list from before the restart, so the first
// conversation after it does not wait for the CLIs. Bootstrap asks them again
// right away; a list for another set of agents (an older or newer version of
// Pocket AI wrote it) is left alone.
func (s *Server) loadProviders() {
	if s.cfg.DataDir == "" {
		return
	}
	b, err := os.ReadFile(s.providersFile())
	if err != nil {
		return
	}
	var saved savedProviders
	if json.Unmarshal(b, &saved) != nil || len(saved.List) != 2+len(agent.ACPAgents) || saved.At.IsZero() {
		return
	}
	s.provMu.Lock()
	if s.provList == nil {
		s.provList, s.provAt = saved.List, saved.At
	}
	s.provMu.Unlock()
}
