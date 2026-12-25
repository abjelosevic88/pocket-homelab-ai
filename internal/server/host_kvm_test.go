package server

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

func TestParseKVMProbeOutput(t *testing.T) {
	raw := `home=/home/pi
os=Linux aarch64
hostname=pi
bridge_version=2.1.222 (Claude Code)
vdi_root=/home/pi/vdi
term_status={"device":"/dev/video0","busy":false,"owner":"","profiles":["1080p-sfmono-11","1080p-menlo-12"],"hidAvailable":true}
___SCREEN_BEGIN___
user@vdi ~ % ls
Projects  Desktop
___SCREEN_END___
hid_fallback=1
`
	home, osName, hostname, missing, screen, kvm := parseKVMProbeOutput(raw)
	if home != "/home/pi" || osName != "Linux aarch64" || hostname != "pi" {
		t.Fatalf("unexpected identity: home=%q os=%q host=%q", home, osName, hostname)
	}
	if missing != "" {
		t.Fatalf("unexpected bridgeMissing: %q", missing)
	}
	if !kvm.TerminalRunning || kvm.CaptureBusy || !kvm.HIDReady || len(kvm.Profiles) != 2 || kvm.CaptureDevice != "/dev/video0" {
		t.Fatalf("unexpected kvm info: %+v", kvm)
	}
	if kvm.VDIRoot != "/home/pi/vdi" {
		t.Fatalf("vdi_root = %q", kvm.VDIRoot)
	}
	if screen != "user@vdi ~ % ls\nProjects  Desktop" {
		t.Fatalf("unexpected screen: %q", screen)
	}
	ready, status := kvmReadySummary(kvm, missing)
	if !ready || status != "Ready" {
		t.Fatalf("ready=%v status=%q", ready, status)
	}
}

func TestKVMReadySummaryStates(t *testing.T) {
	ready, status := kvmReadySummary(store.HostKVMInfo{TerminalRunning: true, CaptureBusy: true, CaptureOwner: "pocket-kvm (pid 123)", HIDReady: true}, "")
	if ready || status != "Browser KVM open" {
		t.Fatalf("browser busy: ready=%v status=%q", ready, status)
	}
	ready, status = kvmReadySummary(store.HostKVMInfo{TerminalRunning: false, HIDReady: true}, "")
	if ready || status != "Terminal daemon stopped" {
		t.Fatalf("daemon stopped: ready=%v status=%q", ready, status)
	}
	ready, status = kvmReadySummary(store.HostKVMInfo{TerminalRunning: true, HIDReady: false}, "")
	if ready || status != "USB keyboard not ready" {
		t.Fatalf("hid off: ready=%v status=%q", ready, status)
	}
}

func TestKVMHelpersAndStoreMigration(t *testing.T) {
	if kvmAllowedModel("opus") != "opus" || kvmAllowedModel("Sonnet") != "sonnet" || kvmAllowedModel("haiku") != "haiku" {
		t.Fatalf("allowed models failed")
	}
	if kvmAllowedModel("claude-opus-5-6") != "" || kvmAllowedModel("fable") != "" {
		t.Fatalf("unsupported models should normalize to empty")
	}
	if !looksLikeKVM(&store.Host{ClaudeBin: "/home/abjelosevic88/vdi-agent/claude"}) {
		t.Fatalf("expected vdi-agent/claude to look like KVM")
	}
	if looksLikeKVM(&store.Host{ClaudeBin: "/usr/local/bin/claude"}) {
		t.Fatalf("regular claude should not look like KVM")
	}

	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	h := &store.Host{
		Name:      "Pi KVM",
		Target:    "pi@100.86.46.121",
		Kind:      "kvm",
		KVMURL:    "https://kvm.bjelke.org",
		KVMRoot:   "/home/pi/vdi",
		ClaudeBin: "/home/pi/vdi-agent/claude",
		Info: store.HostInfo{
			OK:   true,
			Home: "/home/pi",
			KVM:  &store.HostKVMInfo{TerminalRunning: true, HIDReady: true, CaptureDevice: "/dev/video0", VDIRoot: "/home/pi/vdi"},
		},
	}
	if err := st.CreateHost(ctx, h); err != nil {
		t.Fatalf("create host: %v", err)
	}
	got, err := st.GetHost(ctx, h.ID)
	if err != nil {
		t.Fatalf("get host: %v", err)
	}
	if !got.IsKVM() || got.KVMURL != "https://kvm.bjelke.org" || got.KVMRoot != "/home/pi/vdi" {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
	if got.Info.KVM == nil || !got.Info.KVM.TerminalRunning || !got.Info.KVM.HIDReady {
		t.Fatalf("round-trip kvm info mismatch: %+v", got.Info.KVM)
	}
}

func TestKVMRelPath(t *testing.T) {
	h := &store.Host{Kind: "kvm", KVMRoot: "/home/pi/vdi", Info: store.HostInfo{Home: "/home/pi"}}
	if rel, ok := kvmRelPath(h, "/home/pi/vdi", "/home/pi"); !ok || rel != "" {
		t.Fatalf("root mismatch: rel=%q ok=%v", rel, ok)
	}
	if rel, ok := kvmRelPath(h, "/home/pi/vdi/Projects/driving/sim", "/home/pi"); !ok || rel != "Projects/driving/sim" {
		t.Fatalf("subdir mismatch: rel=%q ok=%v", rel, ok)
	}
	if _, ok := kvmRelPath(h, "/home/pi/other", "/home/pi"); ok {
		t.Fatalf("outside path should not match")
	}
	if _, ok := kvmRelPath(&store.Host{Kind: ""}, "/home/pi/vdi", "/home/pi"); ok {
		t.Fatalf("non-kvm host should not match")
	}
}
