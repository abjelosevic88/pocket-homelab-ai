package server

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
)

// An ACP agent (Antigravity) on a machine: its models and modes, asked of it
// there. The server's provider list is this server's own probe, which knows
// nothing of an agent that is only installed on the machine (Antigravity
// usually is not installed here), so a chat on a machine offered only "Its
// default model" and no way to pick one.
//
//	GET /hosts/{id}/models/{provider}?home=<login folder there>[&refresh=1]

const hostModelsTTL = 30 * time.Minute

type hostModelsEntry struct {
	at time.Time
	p  agent.Provider
	mu sync.Mutex // one probe at a time per key
}

var hostModels sync.Map // "host|provider|home" → *hostModelsEntry

// forgetHostModels drops what was asked of a machine (checked again, a login
// signed in or out there).
func forgetHostModels(hostID int64) {
	prefix := strconv.FormatInt(hostID, 10) + "|"
	hostModels.Range(func(k, _ any) bool {
		if s, _ := k.(string); len(s) >= len(prefix) && s[:len(prefix)] == prefix {
			hostModels.Delete(k)
		}
		return true
	})
}

func (s *Server) handleHostModels(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	provider := chi.URLParam(r, "provider")
	ag, ok := agent.ACPAgentByID(provider)
	if !ok {
		writeErr(w, http.StatusBadRequest, "only agents like Antigravity are asked on the machine; the others list their models here")
		return
	}
	h, err := s.checkHostUse(r.Context(), userFrom(r.Context()), id)
	if err == nil && h == nil {
		err = errNoHost
	}
	if err != nil {
		s.fail(w, err, "host")
		return
	}
	if h.Info.Versions[provider] == "" {
		writeErr(w, http.StatusConflict, ag.Name+" is not installed on "+h.Name+" (check the machine again in Settings → Machines)")
		return
	}
	home := r.URL.Query().Get("home")
	if home != "" && !agent.ValidHostHome(provider, h.Info.Home, home) {
		writeErr(w, http.StatusBadRequest, home+" is not a "+ag.Name+" login folder there")
		return
	}
	key := strconv.FormatInt(h.ID, 10) + "|" + provider + "|" + home
	v, _ := hostModels.LoadOrStore(key, &hostModelsEntry{})
	e := v.(*hostModelsEntry)
	e.mu.Lock()
	defer e.mu.Unlock()
	// a failed probe (machine away, not signed in) is asked again sooner
	ttl := hostModelsTTL
	if !e.p.Available {
		ttl = time.Minute
	}
	if queryBool(r, "refresh") || e.at.IsZero() || time.Since(e.at) > ttl {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 75*time.Second)
		e.p = agent.ProbeACPOn(ctx, ag, remoteOf(h), hostBin(h, provider), h.Info.Home, agent.HomeEnv(provider, home), home)
		cancel()
		e.at = time.Now()
		if e.p.Error != "" {
			e.p.Error = h.Name + ": " + e.p.Error
		}
	}
	writeJSON(w, http.StatusOK, e.p)
}
