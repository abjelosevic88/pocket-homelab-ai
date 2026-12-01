package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadPRsForPanel(t *testing.T) {
	bin := t.TempDir()
	gh := "#!/bin/sh\ncase \"$2\" in\n  view) [ \"$3\" = https://github.com/acme/web/pull/7 ] || { echo 'no such PR' >&2; exit 1; }; echo 'title:\tFaster sync'; echo 'state:\tOPEN';;\n  diff) echo 'diff --git a/sync.go b/sync.go'; echo '+fast := true';;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	out := readPRs(context.Background(), nil, t.TempDir(), []string{"https://github.com/acme/web/pull/7", "https://github.com/acme/web/pull/8"}, 100000)
	for _, want := range []string{"## Pull request https://github.com/acme/web/pull/7", "Faster sync", "```diff\ndiff --git a/sync.go b/sync.go\n+fast := true", "## Pull request https://github.com/acme/web/pull/8\nPocket AI could not read it with gh: no such PR"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if prURLRe.MatchString("https://github.com/acme/web/pull/7; rm -rf ~") || !prURLRe.MatchString("https://github.com/acme/web/pull/7") {
		t.Fatal("pull request address check")
	}
}
