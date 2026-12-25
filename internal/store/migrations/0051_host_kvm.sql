-- KVM bridge machines (e.g. Raspberry Pi HDMI+USB KVM running vdiclaude +
-- pocket-terminal) run a single bridged VDI agent, mirror VDI folders under
-- kvm_root, and expose live capture/HID status instead of SSH agent logins.
ALTER TABLE hosts ADD COLUMN kind TEXT NOT NULL DEFAULT '';
ALTER TABLE hosts ADD COLUMN kvm_url TEXT NOT NULL DEFAULT '';
ALTER TABLE hosts ADD COLUMN kvm_root TEXT NOT NULL DEFAULT '';

-- Existing KVM bridge hosts (using vdi-agent/claude or vdiclaude) become KVM
-- machines automatically on upgrade.
UPDATE hosts
SET kind = 'kvm'
WHERE kind = ''
  AND (claude_bin LIKE '%vdi-agent%' OR claude_bin LIKE '%vdiclaude%');
