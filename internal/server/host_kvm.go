package server

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

// KVM bridge machines (e.g. Raspberry Pi HDMI+USB KVM running vdiclaude +
// pocket-terminal): live bridge health, screen preview, and VDI folder sync.

// looksLikeKVM recognizes a KVM bridge from explicit kind or bridge binary path.
func looksLikeKVM(h *store.Host) bool {
	if h == nil {
		return false
	}
	if h.Kind == "kvm" {
		return true
	}
	b := strings.ToLower(h.ClaudeBin)
	return strings.Contains(b, "vdi-agent") || strings.Contains(b, "vdiclaude")
}

// kvmRootOf returns the Pi-side mirrored VDI root folder for a KVM host.
func kvmRootOf(h *store.Host) string {
	if h == nil {
		return ""
	}
	if h.KVMRoot != "" {
		return h.KVMRoot
	}
	if h.Info.KVM != nil && h.Info.KVM.VDIRoot != "" {
		return h.Info.KVM.VDIRoot
	}
	if h.Info.Home != "" {
		return path.Join(h.Info.Home, "vdi")
	}
	return "~/vdi"
}

// kvmAllowedModel normalizes model IDs for a KVM bridge (VDI Claude only accepts
// empty/default, opus, sonnet, or haiku).
func kvmAllowedModel(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "opus":
		return "opus"
	case "sonnet":
		return "sonnet"
	case "haiku":
		return "haiku"
	default:
		return ""
	}
}

// kvmProbeScript collects KVM bridge metadata and pocket-terminal status in one
// fast SSH round trip. Arguments: $1 = bridge CLI path, $2 = configured vdi root,
// $3 = "1" to also capture a live terminal screen text preview.
const kvmProbeScript = `echo "home=$HOME"
echo "os=$(uname -sm 2>/dev/null)"
echo "hostname=$(hostname 2>/dev/null || uname -n)"
bin=$1
case "$bin" in "~/"*) bin="$HOME/${bin#\~/}";; "") bin="$HOME/vdi-agent/claude";; esac
if p=$(command -v "$bin" 2>/dev/null); then
  echo "bridge_version=$("$p" --version 2>&1 </dev/null | head -n 1)"
elif [ -x "$HOME/vdi-agent/claude" ]; then
  echo "bridge_version=$("$HOME/vdi-agent/claude" --version 2>&1 </dev/null | head -n 1)"
else
  echo "bridge_missing=$bin is not found"
fi
vdi=$2
case "$vdi" in "") vdi="$HOME/vdi";; "~") vdi="$HOME";; "~/"*) vdi="$HOME/${vdi#\~/}";; esac
if [ -d "$vdi" ]; then
  echo "vdi_root=$(cd -- "$vdi" && pwd -P)"
else
  echo "vdi_root=$vdi"
fi
key=""
if [ -r "$HOME/.config/pocket-terminal/key" ]; then
  key=$(tr -d '\r\n' < "$HOME/.config/pocket-terminal/key")
fi
if [ -n "$key" ] && command -v curl >/dev/null 2>&1; then
  ts_url=""
  if ts=$(tailscale ip -4 2>/dev/null | head -n 1) && [ -n "$ts" ]; then
    ts_url="http://$ts:8090"
  fi
  st=""
  url=""
  for cand in "${POCKET_TERMINAL_URL:-}" "http://127.0.0.1:8090" "$ts_url"; do
    [ -n "$cand" ] || continue
    st=$(curl -fsS --max-time 3 -H "Authorization: Bearer $key" "$cand/api/status" 2>/dev/null | tr -d '\r\n')
    if [ -n "$st" ]; then
      url="$cand"
      break
    fi
  done
  if [ -n "$st" ]; then
    echo "term_status=$st"
    if [ "$3" = "1" ]; then
      case "$st" in
        *'"busy":true'*|*'"busy": true'*) ;;
        *)
          echo "___SCREEN_BEGIN___"
          curl -fsS --max-time 5 -H "Authorization: Bearer $key" "$url/api/text" 2>/dev/null || true
          echo ""
          echo "___SCREEN_END___"
          ;;
      esac
    fi
  else
    echo "term_err=pocket-terminal daemon is not responding on port 8090"
  fi
else
  echo "term_err=pocket-terminal key (~/.config/pocket-terminal/key) or curl not found"
fi
if [ -w /dev/hidg0 ]; then echo "hid_fallback=1"; fi
`

type pocketTerminalStatus struct {
	Device       string   `json:"device"`
	Busy         bool     `json:"busy"`
	Owner        string   `json:"owner"`
	Profiles     []string `json:"profiles"`
	HIDAvailable bool     `json:"hidAvailable"`
}

func parseKVMProbeOutput(out string) (home, osName, hostname, bridgeMissing, screen string, kvm store.HostKVMInfo) {
	if idx := strings.Index(out, "___SCREEN_BEGIN___\n"); idx >= 0 {
		rest := out[idx+len("___SCREEN_BEGIN___\n"):]
		if end := strings.Index(rest, "\n___SCREEN_END___"); end >= 0 {
			screen = strings.TrimRight(rest[:end], "\r\n")
			out = out[:idx] + rest[end+len("\n___SCREEN_END___"):]
		}
	}
	var hidFallback bool
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "home":
			home = v
		case "os":
			osName = v
		case "hostname":
			hostname = v
		case "bridge_version":
			kvm.BridgeVersion = v
		case "bridge_missing":
			bridgeMissing = v
		case "vdi_root":
			kvm.VDIRoot = v
		case "term_err":
			kvm.Error = v
		case "hid_fallback":
			hidFallback = v == "1"
		case "term_status":
			var st pocketTerminalStatus
			if err := json.Unmarshal([]byte(v), &st); err == nil {
				kvm.TerminalRunning = true
				kvm.CaptureDevice = st.Device
				kvm.CaptureBusy = st.Busy
				kvm.CaptureOwner = st.Owner
				kvm.HIDReady = st.HIDAvailable
				kvm.Profiles = st.Profiles
				kvm.Error = ""
			} else {
				kvm.Error = "could not parse pocket-terminal status"
			}
		}
	}
	if !kvm.TerminalRunning && hidFallback {
		kvm.HIDReady = true
	}
	return
}

// checkKVMHost probes a KVM bridge machine instead of running the regular
// SSH Claude/Codex/Antigravity check (so missing Codex never triggers a warning).
func (s *Server) checkKVMHost(ctx context.Context, h *store.Host) store.HostInfo {
	info := store.HostInfo{
		CheckedAt: store.Now(),
		Versions:  map[string]string{},
		Missing:   map[string]string{},
	}
	out, errOut, err := remoteOf(h).Run(agent.StatusScript(ctx), 25*time.Second, kvmProbeScript, hostBin(h, "claude"), h.KVMRoot, "0")
	if err != nil && !strings.Contains(out, "home=") {
		info.Error = sshError(errOut, err)
		return info
	}
	home, osName, hostname, bridgeMissing, _, kvm := parseKVMProbeOutput(out)
	if home == "" {
		info.Error = "the machine answered, but not like a shell would: " + oneLine(firstNonEmpty(errOut, out), 200)
		return info
	}
	info.Home = home
	info.OS = osName
	info.Hostname = hostname
	info.KVM = &kvm
	if kvm.BridgeVersion != "" {
		info.Versions["claude"] = kvm.BridgeVersion
	}
	if bridgeMissing != "" {
		info.OK = false
		info.Error = bridgeMissing
		return info
	}
	info.OK = true
	return info
}

type kvmStatusResponse struct {
	OK              bool     `json:"ok"`
	Ready           bool     `json:"ready"`
	Status          string   `json:"status"`
	CaptureDevice   string   `json:"capture_device,omitempty"`
	CaptureBusy     bool     `json:"capture_busy"`
	CaptureOwner    string   `json:"capture_owner,omitempty"`
	HIDReady        bool     `json:"hid_ready"`
	Profiles        []string `json:"profiles,omitempty"`
	TerminalRunning bool     `json:"terminal_running"`
	BridgeVersion   string   `json:"bridge_version,omitempty"`
	VDIRoot         string   `json:"vdi_root,omitempty"`
	Screen          string   `json:"screen,omitempty"`
	Error           string   `json:"error,omitempty"`
	CheckedAt       string   `json:"checked_at"`
}

func kvmReadySummary(kvm store.HostKVMInfo, bridgeMissing string) (ready bool, status string) {
	switch {
	case bridgeMissing != "":
		return false, "Bridge CLI missing"
	case !kvm.TerminalRunning:
		return false, "Terminal daemon stopped"
	case kvm.CaptureBusy:
		if strings.Contains(strings.ToLower(kvm.CaptureOwner), "pocket-kvm") {
			return false, "Browser KVM open"
		}
		if kvm.CaptureOwner != "" {
			return false, "Capture busy (" + kvm.CaptureOwner + ")"
		}
		return false, "Capture busy"
	case !kvm.HIDReady:
		return false, "USB keyboard not ready"
	default:
		return true, "Ready"
	}
}

func (s *Server) handleKVMStatus(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	h, err := s.checkHostUse(r.Context(), userFrom(r.Context()), id)
	if err == nil && h == nil {
		err = errNoHost
	}
	if err != nil {
		s.fail(w, err, "kvm status")
		return
	}
	if !h.IsKVM() {
		writeErr(w, http.StatusBadRequest, h.Name+" is not configured as a KVM machine")
		return
	}
	wantScreen := "0"
	if queryBool(r, "screen") {
		wantScreen = "1"
	}
	out, errOut, rerr := remoteOf(h).Run(agent.StatusScript(r.Context()), 20*time.Second, kvmProbeScript, hostBin(h, "claude"), h.KVMRoot, wantScreen)
	if rerr != nil && !strings.Contains(out, "home=") {
		writeJSON(w, http.StatusOK, kvmStatusResponse{
			OK:        false,
			Ready:     false,
			Status:    "Unreachable",
			Error:     sshError(errOut, rerr),
			CheckedAt: store.Now(),
		})
		return
	}
	_, _, _, bridgeMissing, screen, kvm := parseKVMProbeOutput(out)
	ready, status := kvmReadySummary(kvm, bridgeMissing)
	errMsg := kvm.Error
	if bridgeMissing != "" {
		errMsg = bridgeMissing
	}
	writeJSON(w, http.StatusOK, kvmStatusResponse{
		OK:              bridgeMissing == "",
		Ready:           ready,
		Status:          status,
		CaptureDevice:   kvm.CaptureDevice,
		CaptureBusy:     kvm.CaptureBusy,
		CaptureOwner:    kvm.CaptureOwner,
		HIDReady:        kvm.HIDReady,
		Profiles:        kvm.Profiles,
		TerminalRunning: kvm.TerminalRunning,
		BridgeVersion:   kvm.BridgeVersion,
		VDIRoot:         firstNonEmpty(h.KVMRoot, kvm.VDIRoot),
		Screen:          screen,
		Error:           errMsg,
		CheckedAt:       store.Now(),
	})
}

const kvmSyncFoldersScript = `bin=$1
case "$bin" in "~/"*) bin="$HOME/${bin#\~/}";; "") bin="$HOME/vdi-agent/claude";; esac
if ! p=$(command -v "$bin" 2>/dev/null); then
  if [ -x "$HOME/vdi-agent/claude" ]; then p="$HOME/vdi-agent/claude"; else echo "bridge CLI not found: $bin" >&2; exit 2; fi
fi
exec "$p" --sync-folders
`

func (s *Server) handleKVMSyncFolders(w http.ResponseWriter, r *http.Request) {
	if !s.requireRun(w, r) {
		return
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	h, err := s.checkHostUse(r.Context(), userFrom(r.Context()), id)
	if err == nil && h == nil {
		err = errNoHost
	}
	if err != nil {
		s.fail(w, err, "kvm sync")
		return
	}
	if !h.IsKVM() {
		writeErr(w, http.StatusBadRequest, h.Name+" is not configured as a KVM machine")
		return
	}
	out, errOut, rerr := remoteOf(h).Run(r.Context(), 45*time.Second, kvmSyncFoldersScript, hostBin(h, "claude"))
	if rerr != nil {
		msg := firstNonEmpty(strings.TrimSpace(errOut), strings.TrimSpace(out), remoteErr(errOut, rerr))
		s.fail(w, badRequest(h.Name+": "+oneLine(msg, 300)), "kvm sync")
		return
	}
	msg := strings.TrimSpace(out)
	if msg == "" {
		msg = "VDI folders synced"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"message":  msg,
		"vdi_root": kvmRootOf(h),
	})
}
