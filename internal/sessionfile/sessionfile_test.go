package sessionfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const log = `{"type":"user","uuid":"one","sessionId":"old","message":{"content":"first"}}
{"type":"assistant","uuid":"r1","sessionId":"old","message":{"content":[{"type":"text","text":"REPLY"}]}}
{"type":"user","uuid":"t1","sessionId":"old","message":{"content":[{"type":"tool_result","tool_use_id":"x","content":"a lot of output"}]}}
{"type":"attachment","uuid":"f1","sessionId":"old","attachment":{"type":"file","content":"a whole file"}}
{"type":"attachment","uuid":"q1","sessionId":"old","attachment":{"type":"queued_command","prompt":"sent meanwhile"}}
{"type":"user","uuid":"two","sessionId":"old","message":{"content":[{"type":"text","text":"second"}]}}
not json
{"type":"assistant","uuid":"r2","sessionId":"old","message":{"content":[{"type":"text","text":"LATER"}]}}
`

func TestPromptsListsOnlyWhatCanBeAMessage(t *testing.T) {
	var out bytes.Buffer
	if err := Prompts(strings.NewReader(log), &out); err != nil {
		t.Fatal(err)
	}
	lines, end, err := ReadPrompts(&out)
	if err != nil || end != int64(len(log)) || len(lines) != 3 {
		t.Fatalf("%d lines, end %d of %d, %v", len(lines), end, len(log), err)
	}
	for i, uuid := range []string{"one", "q1", "two"} {
		l := lines[i]
		if !strings.Contains(string(l.Data), `"uuid":"`+uuid+`"`) || !strings.HasPrefix(log[l.Offset:], string(l.Data)+"\n") {
			t.Fatalf("line %d: %d %s", i, l.Offset, l.Data)
		}
	}
}

// An answer cut short on its way is not taken for a shorter file.
func TestReadPromptsWantsTheEnd(t *testing.T) {
	var out bytes.Buffer
	if err := Prompts(strings.NewReader(log), &out); err != nil {
		t.Fatal(err)
	}
	whole := out.String()
	for _, cut := range []int{0, 10, len(whole) / 2, len(whole) - len("end 123\n")} {
		if _, _, err := ReadPrompts(strings.NewReader(whole[:cut])); err == nil {
			t.Fatalf("cut at %d was taken as whole", cut)
		}
	}
}

func TestCut(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "old.jsonl")
	if err := os.WriteFile(src, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	limit := int64(strings.Index(log, `{"type":"user","uuid":"two"`))
	if err := Cut(src, limit, "new"); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "new.jsonl"))
	if n := strings.Count(string(got), "\n"); n != 5 || strings.Contains(string(got), `"old"`) || strings.Count(string(got), `"sessionId":"new"`) != 5 ||
		strings.Contains(string(got), "second") || !strings.Contains(string(got), "sent meanwhile") {
		t.Fatalf("wrong copy (%d lines): %s", n, got)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "new.jsonl")); fi.Mode().Perm() != 0o600 {
		t.Fatal("the copy must be private")
	}
	if b, _ := os.ReadFile(src); string(b) != log {
		t.Fatal("the original changed")
	}
	// never over a session that is there, never outside the folder
	if err := Cut(src, limit, "new"); err == nil {
		t.Fatal("wrote over a session")
	}
	if err := Cut(src, limit, "../out"); err == nil {
		t.Fatal("took a path for an id")
	}
}
