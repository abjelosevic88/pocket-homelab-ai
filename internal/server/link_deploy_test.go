package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	core "github.com/abjelosevic88/pocket-homelab-core/sdk"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

func TestDeployScripts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	origin, repo := filepath.Join(home, "origin.git"), filepath.Join(home, "repo")
	gitT(t, home, "init", "-q", "--bare", "-b", "main", origin)
	gitT(t, home, "clone", "-q", origin, repo)
	gitT(t, repo, "commit", "-q", "--allow-empty", "-m", "first")
	gitT(t, repo, "push", "-q", "origin", "main")
	gitT(t, repo, "checkout", "-q", "-b", "as-8-memory")
	gitT(t, repo, "commit", "-q", "--allow-empty", "-m", "memory for all users")
	ctx := context.Background()

	// the item's branch: new on origin, one uncommitted file where it is checked out
	_ = os.WriteFile(filepath.Join(repo, "wip.txt"), []byte("x"), 0o644)
	out, errOut, err := shOn(ctx, nil, 20*time.Second, wtDeployBranches, repo, "d:"+repo, "b:nope")
	if err != nil {
		t.Fatal(err, errOut)
	}
	c := splitLines(kv(out)["c"])
	if len(c) != 1 || !strings.HasPrefix(c[0], "as-8-memory|") || !strings.Contains(c[0], "|-1|1|") || !strings.HasSuffix(c[0], "|memory for all users") {
		t.Fatalf("branches: %q", out)
	}

	// pushed when origin lacks it, then nothing to push
	out, errOut, err = shOn(ctx, nil, 20*time.Second, wtDeployPush, repo, "as-8-memory")
	if m := kv(out); err != nil || m["pushed"] != "new" || len(m["sha"]) != 40 {
		t.Fatalf("push: %q %q %v", out, errOut, err)
	}
	gitT(t, repo, "commit", "-q", "--allow-empty", "-m", "second")
	if m := kv(mustSh(t, wtDeployPush, repo, "as-8-memory")); m["pushed"] != "1" {
		t.Fatalf("push 1: %v", m)
	}
	if m := kv(mustSh(t, wtDeployPush, repo, "as-8-memory")); m["pushed"] != "" || m["sha"] == "" {
		t.Fatalf("nothing to push: %v", m)
	}
	if m := kv(mustSh(t, wtDeployPush, repo, "nope")); !strings.Contains(m["err"], "no branch nope") {
		t.Fatalf("missing branch: %v", m)
	}

	// run detached, poll until it ends; a second start while it runs is refused
	script := "export POCKET_BRANCH=" + deployQuote("as-8-memory") + "\n" + deployCdScript("~/repo") +
		"set -e\nprintf '\\033[32mbuilding\\033[0m %s\\n' \"$POCKET_BRANCH\"\nsleep 1\necho https://app.example.org\n"
	m := kv(mustSh(t, wtDeployStart, "github.com-o-r", "7", script))
	if m["started"] == "" {
		t.Fatalf("start: %v", m)
	}
	time.Sleep(300 * time.Millisecond)
	if m := kv(mustSh(t, wtDeployStart, "github.com-o-r", "8", script)); m["busy"] != "7" {
		t.Fatalf("second start: %v", m)
	}
	var meta map[string]string
	var logText string
	for i := 0; i < 50; i++ {
		out := mustSh(t, wtDeployPoll, "github.com-o-r", "7")
		head, body, _ := strings.Cut(out, "@@log\n")
		meta, logText = kv(head), body
		if meta["exit"] != "" {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if meta["exit"] != "0" {
		t.Fatalf("poll: %v %q", meta, logText)
	}
	if got := cleanLog(logText); !strings.HasPrefix(got, "building as-8-memory\n") {
		t.Fatalf("log: %q", got)
	}
	if u := lastURL(logText); u != "https://app.example.org" {
		t.Fatalf("url: %q", u)
	}
	if m := kv(mustSh(t, wtDeployPoll, "github.com-o-r", "6")); m["gone"] != "1" {
		t.Fatalf("other id: %v", m)
	}
}

func mustSh(t *testing.T, script string, args ...string) string {
	t.Helper()
	out, errOut, err := shOn(context.Background(), nil, 20*time.Second, script, args...)
	if err != nil {
		t.Fatalf("%v: %s", err, errOut)
	}
	return out
}

func TestDeployHelpers(t *testing.T) {
	if got := cleanLog("a\x1b[1mb\x1b[0m\n10%\r50%\r100%\n"); got != "ab\n100%\n" {
		t.Fatalf("cleanLog: %q", got)
	}
	if deployDir("github.com/abjelosevic-athenastudio/athena") != "github.com-abjelosevic-athenastudio-athena" {
		t.Fatal(deployDir("github.com/abjelosevic-athenastudio/athena"))
	}
	if deployCdScript("/work/a b") != "cd -- '/work/a b' || exit 3\n" || deployQuote("it's") != `'it'\''s'` {
		t.Fatal("quoting")
	}
	if lastURL("done\nnot a url at the end") != "" {
		t.Fatal("lastURL")
	}
}

func TestDeployMergeBase(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	origin, repo := filepath.Join(home, "origin.git"), filepath.Join(home, "repo")
	gitT(t, home, "init", "-q", "--bare", "-b", "development", origin)
	gitT(t, home, "clone", "-q", origin, repo)
	write := func(name, body string) { _ = os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644) }
	write("a.txt", "a\n")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "first")
	gitT(t, repo, "push", "-q", "origin", "development")
	gitT(t, repo, "remote", "set-head", "origin", "development")
	gitT(t, repo, "checkout", "-q", "-b", "feat/x")
	write("b.txt", "b\n")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "feature")
	gitT(t, repo, "push", "-q", "origin", "feat/x")
	// development moves on without touching the feature's file
	gitT(t, repo, "checkout", "-q", "development")
	write("c.txt", "c\n")
	gitT(t, repo, "add", ".")
	gitT(t, repo, "commit", "-q", "-m", "dev work")
	gitT(t, repo, "push", "-q", "origin", "development")
	gitT(t, repo, "checkout", "-q", "feat/x") // someone's checkout: the merge must not touch it
	ctx := context.Background()

	out, _, err := shOn(ctx, nil, 30*time.Second, wtDeployBehind, repo, "feat/x")
	if err != nil || !strings.Contains(out, "base=development") || !strings.Contains(out, "behind=1") || !strings.Contains(out, "clean=1") {
		t.Fatalf("behind: %q %v", out, err)
	}
	if out, _, _ = shOn(ctx, nil, 30*time.Second, wtDeployBehind, repo, "development"); strings.TrimSpace(out) != "" {
		t.Fatalf("the base itself is never behind: %q", out)
	}

	out, _, err = shOn(ctx, nil, time.Minute, wtDeployMergeBase, repo, "feat/x")
	m := kv(out)
	if err != nil || !strings.HasSuffix(m["merged"], " development") {
		t.Fatalf("merge: %q %v", out, err)
	}
	if sha, _, _ := strings.Cut(m["merged"], " "); gitT(t, origin, "rev-parse", "refs/heads/feat/x") != sha {
		t.Fatal("the merge was not pushed")
	}
	if gitT(t, repo, "status", "--porcelain") != "" || gitT(t, repo, "log", "-1", "--format=%s") != "feature" {
		t.Fatal("the checkout changed")
	}
	if out, _, _ = shOn(ctx, nil, 30*time.Second, wtDeployBehind, repo, "feat/x"); !strings.Contains(out, "behind=0") {
		t.Fatalf("still behind after the merge: %q", out)
	}
	if out, _, _ = shOn(ctx, nil, time.Minute, wtDeployMergeBase, repo, "feat/x"); strings.TrimSpace(out) != "" {
		t.Fatalf("nothing to merge: %q", out)
	}

	// both change the same file: conflicts named, nothing pushed
	gitT(t, repo, "pull", "-q", "--ff-only", "origin", "feat/x")
	write("a.txt", "feature\n")
	gitT(t, repo, "commit", "-q", "-am", "feature edits a")
	gitT(t, repo, "push", "-q", "origin", "feat/x")
	before := gitT(t, origin, "rev-parse", "refs/heads/feat/x")
	gitT(t, repo, "checkout", "-q", "development")
	write("a.txt", "development\n")
	gitT(t, repo, "commit", "-q", "-am", "dev edits a")
	gitT(t, repo, "push", "-q", "origin", "development")
	gitT(t, repo, "checkout", "-q", "feat/x")
	out, _, _ = shOn(ctx, nil, 30*time.Second, wtDeployBehind, repo, "feat/x")
	if !strings.Contains(out, "clean=0") || !strings.Contains(out, "conflict=a.txt") {
		t.Fatalf("conflict check: %q", out)
	}
	out, _, _ = shOn(ctx, nil, time.Minute, wtDeployMergeBase, repo, "feat/x")
	if strings.TrimSpace(kv(out)["conflict"]) != "a.txt" || gitT(t, origin, "rev-parse", "refs/heads/feat/x") != before {
		t.Fatalf("conflict merge: %q", out)
	}
	if strings.Count(gitT(t, repo, "worktree", "list"), "\n") != 0 {
		t.Fatal("a merge worktree was left behind")
	}
}

func TestFailureReason(t *testing.T) {
	migrator := `error [2026-11-02 09:37:09.877] [DbMigratorJob] Database migration job failed
{
  "data": {
    "errorMessage": "Error: Refusing to migrate: 13 applied migration created_at values do not exist in the current journal: 1793349881772. Restore the matching journal history before migrating.",
    "stack": "Error: Error: Refusing to migrate: 13 applied\n    at handleSafeCallError (index.ts:138:42)"
  }
}
/work/athena-instance/apps/db-migrator-job:
[ERR_PNPM_RECURSIVE_RUN_FIRST_FAIL] db-migrator-job@0.0.0 start: ` + "`tsx src/main.ts migrate`" + `
Exit status 1
[ELIFECYCLE] Command failed with exit code 1.
`
	for log, want := range map[string]string{
		migrator: "Refusing to migrate: 13 applied migration created_at values do not exist in the current journal: 1793349881772. Restore the matching journal history before migrating.",
		"building\n! 2 migration(s) of x were not applied: regenerate them\n": "2 migration(s) of x were not applied: regenerate them",
		"fatal: couldn't find remote ref feat/x\n":                            "fatal: couldn't find remote ref feat/x",
		"all good\n": "",
	} {
		if got := failureReason(log); got != want {
			t.Errorf("failureReason:\n got %q\nwant %q", got, want)
		}
	}
}

func TestDeployCheck(t *testing.T) {
	s, _, _ := testServer(t)
	cfg := deployConfig{Run: []string{"true"}, Check: `echo "! Resets the database: $POCKET_BRANCH"; echo; echo "Adds 1 migration(s): 0042_x"`}
	v := s.deployCheck(context.Background(), "github.com/o/r", cfg, "as-8")
	if v.Error != "" || len(v.Lines) != 2 || !v.Lines[0].Warn || v.Lines[0].Text != "Resets the database: as-8" || v.Lines[1].Warn || v.Lines[1].Text != "Adds 1 migration(s): 0042_x" {
		t.Fatalf("check: %+v", v)
	}
	if v := s.deployCheck(context.Background(), "github.com/o/r", deployConfig{Run: []string{"true"}}, "as-8"); len(v.Lines) != 0 || v.Error != "" {
		t.Fatalf("no check: %+v", v)
	}
}

// A person's own deploy wins for them (its own slot); everyone else keeps the
// shared one, which runs on its machine for anyone who may run agents.
func TestDeployPerPerson(t *testing.T) {
	s, h, _ := testServer(t)
	ctx := context.Background()
	s.cfg.PeopleDir = t.TempDir()
	_, owner := person(t, s, h, "owner@x", "admin", true)
	_, ana := person(t, s, h, "ana@x", "member", true)
	_, bo := person(t, s, h, "bo@x", "member", true)
	_, cy := person(t, s, h, "cy@x", "member", false)
	staging := &store.Host{Name: "staging", Target: "deploy@staging"} // the owner's machine
	box := &store.Host{Name: "ana-box", Target: "ana@box", UserID: ana.ID}
	for _, x := range []*store.Host{staging, box} {
		if err := s.store.CreateHost(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	save := func(slot string, c deployConfig) {
		b, _ := json.Marshal(c)
		if err := s.store.SaveProjectSettings(ctx, deployKey(slot), string(b)); err != nil {
			t.Fatal(err)
		}
	}
	const project = "github.com/o/r"
	save(project, deployConfig{HostID: staging.ID, Run: []string{"deploy"}})
	save(mineSlot(project, ana.ID), deployConfig{HostID: box.ID, Run: []string{"mine"}})

	if d := s.deployFor(ctx, project, ana); !d.ok || !d.mine || d.slot != project+"@"+strconv.FormatInt(ana.ID, 10) || d.cfg.Run[0] != "mine" {
		t.Fatalf("ana: %+v", d)
	}
	if th, err := s.deployTarget(ctx, ana, s.deployFor(ctx, project, ana)); err != nil || th.ID != box.ID {
		t.Fatalf("ana's target: %v %v", th, err)
	}
	d := s.deployFor(ctx, project, bo)
	if !d.ok || d.mine || d.slot != project || d.cfg.Run[0] != "deploy" {
		t.Fatalf("bo: %+v", d)
	}
	if !s.jailed(ctx, bo.ID) || s.mayUseHost(ctx, bo.ID, staging) {
		t.Fatal("bo should not run agents on the owner's machine")
	}
	if th, err := s.deployTarget(ctx, bo, d); err != nil || th.ID != staging.ID {
		t.Fatalf("bo deploys with the shared one: %v %v", th, err)
	}
	if _, err := s.deployTarget(ctx, cy, s.deployFor(ctx, project, cy)); err == nil {
		t.Fatal("cy may not run agents")
	}
	// someone's own deploy on a machine they no longer may use is refused
	if _, err := s.deployTarget(ctx, bo, deploySetup{cfg: deployConfig{HostID: box.ID}, ok: true, mine: true}); err == nil {
		t.Fatal("bo on ana's box")
	}
	// Pocket AI's own server runs deploys unsandboxed: only its owner sets them up
	if _, err := s.mayDeployOn(ctx, bo, 0); err == nil {
		t.Fatal("sandboxed person set up a deploy on Pocket AI's server")
	}
	if _, err := s.mayDeployOn(ctx, owner, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.deployTarget(ctx, bo, deploySetup{ok: true, mine: true}); err == nil {
		t.Fatal("bo's own deploy on Pocket AI's server")
	}
	if deployDir(mineSlot(project, ana.ID)) == deployDir(project) {
		t.Fatal("own slot shares the target's state folder")
	}
}

func TestDeployTestRun(t *testing.T) {
	// a UI test run is told apart by its note, and its report is the last line it prints
	if !isTestRun(&store.Deploy{Note: testNote + "Pushed 1 commit(s) of a to origin.\n"}) || isTestRun(&store.Deploy{Note: "Quick redeploy.\n"}) {
		t.Fatal("isTestRun")
	}
	log := "uitest 20261209-pr7: FAILED — 1 of 20 test(s) failed\nreport: https://uitest.example.org/20261209-pr7/\nhttps://uitest.example.org/20261209-pr7/\n"
	if u := lastURL(log); u != "https://uitest.example.org/20261209-pr7/" {
		t.Fatalf("report url: %q", u)
	}
	if why := failureReason(log); !strings.Contains(why, "FAILED") {
		t.Fatalf("reason: %q", why)
	}
	var c deployConfig
	if err := json.Unmarshal([]byte(`{"host_id":2,"run":["deploy"],"test":["athena-uitest \"$POCKET_BRANCH\""]}`), &c); err != nil || len(c.Test) != 1 {
		t.Fatalf("config: %+v %v", c, err)
	}
}

// A run says how it went in one "pocket-result:" line: the last one counts,
// and only when it is a JSON object of a sane size.
func TestDeployResultLine(t *testing.T) {
	look := `{"v":1,"outcome":"look","label":"Needs a look","reason":"1 of 4 checks could not be confirmed","deployed":true,"dir":"/work/uitest-runs/20261217-pr7"}`
	failed := `{"v":1,"outcome":"failed","label":"Failed","reason":"2 checks failed","deployed":false}`
	url := "https://uitest.example.org/20261217-pr7/"
	log := "building\npocket-result: " + failed + "\nmore output\n  pocket-result:   " + look + "  \n" + url + "\n"
	if got := string(deployResult(log)); got != look {
		t.Fatalf("the last line wins: %q", got)
	}
	if u := lastURL(log); u != url {
		t.Fatalf("the address is still the last line: %q", u)
	}
	for name, log := range map[string]string{
		"none":          "all good\n" + url + "\n",
		"invalid JSON":  "pocket-result: " + look + "\npocket-result: {\"outcome\":\"passed\"\n",
		"not an object": "pocket-result: " + look + "\npocket-result: [1,2]\n",
		"a word":        "pocket-result: passed\n",
		"too big":       "pocket-result: " + look + "\npocket-result: {\"outcome\":\"passed\",\"pad\":\"" + strings.Repeat("x", deployResultMax) + "\"}\n",
		"mid-line":      "see pocket-result: " + look + "\n",
	} {
		if got := deployResult(log); got != nil {
			t.Errorf("%s: got a result %q", name, got)
		}
	}
	// just under the limit is kept
	big := `{"outcome":"passed","pad":"` + strings.Repeat("x", deployResultMax-40) + `"}`
	if got := deployResult("pocket-result: " + big + "\n"); len(got) != len(big) {
		t.Fatalf("a result of %d bytes was dropped", len(big))
	}

	// the result line is data, never the reason of a failure
	if why := failureReason("! 2 checks failed\npocket-result: " + failed + "\n" + url + "\n"); why != "2 checks failed" {
		t.Fatalf("reason: %q", why)
	}
	if why := failureReason("tests ran\npocket-result: " + failed + "\n" + url + "\n"); why != "" {
		t.Fatalf("the result line was taken as the reason: %q", why)
	}

	// outcome: the result's, kept as it is when it is not one of the known ones
	for raw, want := range map[string]string{look: "look", `{"outcome":"flaky"}`: "flaky", `{"outcome":7}`: "", `{"v":1}`: "", "": ""} {
		if got := (&store.Deploy{Result: json.RawMessage(raw)}).Outcome(); got != want {
			t.Errorf("outcome of %q: %q, want %q", raw, got, want)
		}
	}

	// the kept end of a log starts at a line
	if got := logEnd("first line\nsecond line\nthird\n", 15); got != "third\n" {
		t.Fatalf("logEnd: %q", got)
	}
	if got := logEnd("short\n", 100); got != "short\n" {
		t.Fatalf("logEnd: %q", got)
	}
}

// A test that left the target alone (deployed: false), or was skipped, is not
// what runs there: "current" stays the deploy before it.
func TestDeployResultCurrent(t *testing.T) {
	s, h, _ := testServer(t)
	ctx := context.Background()
	_, u := person(t, s, h, "ana@x", "member", true)
	const slot = "github.com/o/r"
	add := func(branch, status, note, result string) *store.Deploy {
		t.Helper()
		d := &store.Deploy{UserID: u.ID, Project: slot, Branch: branch, Status: "running", Note: note}
		if err := s.store.CreateDeploy(ctx, d); err != nil {
			t.Fatal(err)
		}
		d.Status, d.FinishedAt = status, store.Now()
		if result != "" {
			d.Result = json.RawMessage(result)
		}
		if err := s.store.UpdateDeploy(ctx, d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	current := func() int64 {
		t.Helper()
		d, err := s.store.LastGoodDeploy(ctx, slot)
		if err != nil {
			t.Fatal(err)
		}
		if d == nil {
			return 0
		}
		return d.ID
	}
	if current() != 0 {
		t.Fatal("nothing deployed yet")
	}
	deployed := add("as-1", "ok", "", "")
	if current() != deployed.ID {
		t.Fatal("a run without a result counts as before")
	}
	beside := add("as-2", "ok", testNote, `{"outcome":"passed","deployed":false}`)
	skipped := add("as-3", "ok", testNote, `{"outcome":"skipped","label":"Skipped","reason":"it would have needed a deploy"}`)
	add("as-4", "failed", testNote, `{"outcome":"failed","deployed":true}`)
	if current() != deployed.ID {
		t.Fatalf("current is %d, want the deploy %d (%d served its builds beside it, %d was skipped)", current(), deployed.ID, beside.ID, skipped.ID)
	}
	if d, _ := s.store.LatestDeploy(ctx, slot); d == nil || d.Branch != "as-4" {
		t.Fatalf("latest is still the newest run: %+v", d)
	}
	look := add("as-5", "ok", testNote, `{"outcome":"look","label":"Needs a look","reason":"1 of 4 checks could not be confirmed","deployed":true}`)
	if current() != look.ID {
		t.Fatal("a test that deployed the branch is what runs there")
	}
	odd := add("as-6", "ok", testNote, `{"outcome":"passed","deployed":"no"}`) // only a plain false means "left alone"
	if current() != odd.ID {
		t.Fatal("deployed must be false to leave the run out")
	}

	// the shape every answer gives a deploy: result (the object or null) and outcome
	shape := func(d *store.Deploy) map[string]any {
		t.Helper()
		got, err := s.store.GetDeploy(ctx, d.ID)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(s.viewDeploy(ctx, u, got))
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err, string(b))
		}
		return m
	}
	m := shape(look)
	res, _ := m["result"].(map[string]any)
	if m["outcome"] != "look" || res["label"] != "Needs a look" || res["deployed"] != true || m["status"] != "ok" || m["test"] != true {
		t.Fatalf("view: %v", m)
	}
	m = shape(deployed)
	if v, has := m["result"]; !has || v != nil || m["outcome"] != "" {
		t.Fatalf("view without a result: %v", m)
	}
}

func TestDeployFilePath(t *testing.T) {
	for in, want := range map[string]string{
		"":                                      "index.html",
		"index.html":                            "index.html",
		"visual/":                               "visual/index.html",
		"visual/desktop-light/step-x.after.png": "visual/desktop-light/step-x.after.png",
		"./":                                    "index.html",
		"./a//b.png":                            "a/b.png",
		"a/..b/c..txt":                          "a/..b/c..txt",
		"with space/ž.png":                      "with space/ž.png",
	} {
		if got, ok := deployFilePath(in); !ok || got != want {
			t.Errorf("path %q: %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"/etc/passwd", "..", "../x", "a/../../x", "a/../b", "a/..", "x\x00.png", "a\nb", "a\rb", `a\..\b`, ".", "//etc/passwd", strings.Repeat("a/", 600)} {
		if got, ok := deployFilePath(bad); ok {
			t.Errorf("path %q was let through as %q", bad, got)
		}
	}
	dir := func(result string) string { return deployReportDir(&store.Deploy{Result: json.RawMessage(result)}) }
	if got := dir(`{"dir":"/work/uitest-runs/20261217-pr7/"}`); got != "/work/uitest-runs/20261217-pr7" {
		t.Fatalf("dir: %q", got)
	}
	for _, bad := range []string{``, `{}`, `{"dir":""}`, `{"dir":"runs/x"}`, `{"dir":"~/runs"}`, `{"dir":"/"}`, `{"dir":"//"}`, `{"dir":"/a\nb"}`, `{"dir":7}`} {
		if got := dir(bad); got != "" {
			t.Errorf("dir of %s: %q", bad, got)
		}
	}
	for name, want := range map[string]string{
		"index.html": "text/html; charset=utf-8", "report.JSON": "application/json", "run.log": "text/plain; charset=utf-8", "steps.mjs": "text/plain; charset=utf-8",
		"notes.md": "text/plain; charset=utf-8", "a.txt": "text/plain; charset=utf-8", "a.png": "image/png", "a.jpg": "image/jpeg", "a.webp": "image/webp",
		"a.svg": "image/svg+xml", "a.css": "text/css; charset=utf-8", "a.js": "text/javascript; charset=utf-8", "trace.zip": "application/zip",
		"video.webm": "video/webm", "a.bin": "application/octet-stream", "noext": "application/octet-stream",
	} {
		if got := deployFileType(name); got != want {
			t.Errorf("type of %s: %q, want %q", name, got, want)
		}
	}
}

// linkApp lets a test call the app-link endpoints as the person with that email.
func linkApp(t *testing.T, s *Server, h http.Handler, email string) *client {
	t.Helper()
	coreUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"active": true, "kind": "delegated", "scope": ThreadsScope, "audience": "ai",
			"app":  map[string]any{"slug": "projects"},
			"user": map[string]any{"id": 7, "sub": "sub-" + email, "email": email, "name": email}})
	}))
	t.Cleanup(coreUp.Close)
	s.core = core.New(coreUp.URL, core.Options{DB: s.store.DB, Token: "app"})
	return &client{t: t, h: h, token: "pcx_valid"}
}

// The files of a run's report, read from the folder its result names.
func TestDeployFile(t *testing.T) {
	s, h, _ := testServer(t)
	deployFiles = &deployFileCache{m: map[string]*deployFileKept{}} // nothing kept from another test's deploys
	ctx := context.Background()
	_, u := person(t, s, h, "ana@x", "member", true)
	root := t.TempDir()
	run, outside := filepath.Join(root, "runs", "20261217 pr7"), filepath.Join(root, "outside")
	write := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	png := "\x89PNG\r\n\x1a\n\x00\x00\xff\xfe binary \x00 end"
	write(filepath.Join(run, "index.html"), "<h1>Report</h1><script>alert(1)</script>")
	write(filepath.Join(run, "visual", "desktop-light", "step-x.after.png"), png)
	write(filepath.Join(run, "visual", "index.html"), "pictures")
	write(filepath.Join(run, "it's $HOME `x`.txt"), "odd name")
	write(filepath.Join(outside, "secret.txt"), "secret")
	write(filepath.Join(run, "real.txt"), "inside")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(run, "leak.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(run, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(run, "alias.txt")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(run, "big.webm"), "")
	if err := os.Truncate(filepath.Join(run, "big.webm"), deployFileMax+1); err != nil {
		t.Fatal(err)
	}
	add := func(result string) *store.Deploy {
		t.Helper()
		d := &store.Deploy{UserID: u.ID, Project: "github.com/o/r", Branch: "as-8", Status: "running", Note: testNote}
		if err := s.store.CreateDeploy(ctx, d); err != nil {
			t.Fatal(err)
		}
		d.Status, d.FinishedAt = "ok", store.Now()
		if result != "" {
			d.Result = json.RawMessage(result)
		}
		if err := s.store.UpdateDeploy(ctx, d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	dirJSON, _ := json.Marshal(run)
	d := add(`{"outcome":"passed","deployed":false,"dir":` + string(dirJSON) + `}`)

	read := func(rel string) (string, error) {
		t.Helper()
		p, ok := deployFilePath(rel)
		if !ok {
			t.Fatalf("bad path %q", rel)
		}
		b, err := s.deployFile(ctx, d, p)
		return string(b), err
	}
	for rel, want := range map[string]string{
		"": "<h1>Report</h1><script>alert(1)</script>", "visual/": "pictures", "visual/desktop-light/step-x.after.png": png,
		"it's $HOME `x`.txt": "odd name", "alias.txt": "inside",
	} {
		if got, err := read(rel); err != nil || got != want {
			t.Errorf("file %q: %q %v", rel, got, err)
		}
	}
	// links that lead out of the folder, folders and missing files: not there
	for _, rel := range []string{"leak.txt", "out/secret.txt", "visual", "nope.png", "visual/desktop-light/"} {
		if got, err := read(rel); err != errDeployFileNone {
			t.Errorf("file %q: %q %v, want none", rel, got, err)
		}
	}
	if _, err := read("big.webm"); err != errDeployFileBig {
		t.Fatalf("big file: %v", err)
	}
	// read once: a second look does not go to the machine again
	if err := os.Remove(filepath.Join(run, "visual", "index.html")); err != nil {
		t.Fatal(err)
	}
	if got, err := read("visual/"); err != nil || got != "pictures" {
		t.Fatalf("second look: %q %v", got, err)
	}
	// a run that named no folder has no files
	if _, err := s.deployFile(ctx, add(""), "index.html"); err != errDeployFileNone {
		t.Fatalf("no result: %v", err)
	}
	if _, err := s.deployFile(ctx, add(`{"outcome":"passed","dir":"runs/relative"}`), "index.html"); err != errDeployFileNone {
		t.Fatalf("relative dir: %v", err)
	}

	// over the API: an app-link token, the right type, and never run as this origin
	app := linkApp(t, s, h, "ana@x")
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer "+app.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	base := "/api/v1/link/deploys/" + strconv.FormatInt(d.ID, 10)
	w := get(base + "/file?path=")
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("Content-Security-Policy") != "sandbox" ||
		w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Body.String(), "<h1>Report</h1>") {
		t.Fatalf("index: %d %v %q", w.Code, w.Header(), w.Body.String())
	}
	w = get(base + "/file?path=visual/desktop-light/step-x.after.png")
	if w.Code != 200 || w.Header().Get("Content-Type") != "image/png" || w.Header().Get("Content-Security-Policy") != "sandbox" || !bytes.Equal(w.Body.Bytes(), []byte(png)) {
		t.Fatalf("picture: %d %v", w.Code, w.Header())
	}
	for path, code := range map[string]int{
		base + "/file?path=../outside/secret.txt": 400,
		base + "/file?path=/etc/passwd":           400,
		base + "/file?path=a%0Ab":                 400,
		base + "/file?path=leak.txt":              404,
		base + "/file?path=nope.png":              404,
		base + "/file?path=big.webm":              413,
		"/api/v1/link/deploys/99999/file?path=":   404,
	} {
		if w := get(path); w.Code != code {
			t.Errorf("GET %s: %d, want %d (%s)", path, w.Code, code, w.Body.String())
		}
	}
	req := httptest.NewRequest("GET", base+"/file?path=", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Fatalf("without a token: %d", rec.Code)
	}
	// the deploy itself carries the result
	var got struct {
		Outcome string         `json:"outcome"`
		Result  map[string]any `json:"result"`
	}
	app.want("GET", base, nil, 200, &got)
	if got.Outcome != "passed" || got.Result["dir"] != run || got.Result["deployed"] != false {
		t.Fatalf("deploy: %+v", got)
	}
}

func TestDeployFileCache(t *testing.T) {
	c := &deployFileCache{m: map[string]*deployFileKept{}}
	now := time.Now()
	for i := 0; i < deployFilesMost+10; i++ {
		c.put("f"+strconv.Itoa(i), &deployFileKept{data: make([]byte, 10), at: now.Add(time.Duration(i) * time.Millisecond)})
	}
	if len(c.m) != deployFilesMost || c.size != deployFilesMost*10 || c.get("f0") != nil || c.get("f"+strconv.Itoa(deployFilesMost+9)) == nil {
		t.Fatalf("count limit: %d files, %d bytes", len(c.m), c.size)
	}
	c = &deployFileCache{m: map[string]*deployFileKept{}}
	for i := 0; i < 5; i++ {
		c.put("big"+strconv.Itoa(i), &deployFileKept{data: make([]byte, 20<<20), at: now.Add(time.Duration(i) * time.Millisecond)})
	}
	if c.size > deployFilesMostSize || len(c.m) != 3 || c.get("big4") == nil || c.get("big1") != nil {
		t.Fatalf("size limit: %d files, %d bytes", len(c.m), c.size)
	}
	c.put("old", &deployFileKept{data: []byte("x"), at: now.Add(-deployFilesKeep - time.Second)})
	c.put("miss", &deployFileKept{err: errDeployFileNone, at: now.Add(-deployFilesMissKeep - time.Second)})
	if c.get("old") != nil || c.get("miss") != nil {
		t.Fatal("old files are read again")
	}
}

// The item's text and "started automatically" reach the commands.
func TestDeployRefTextAndAuto(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const slot = "github.com/o/r"
	d := &store.Deploy{ID: 41, Project: slot, Branch: "as-8-memory", SHA: "abc123", Ref: "AS-8", Source: "projects"}
	commands := []string{`echo "auto=${POCKET_AUTO:-0} test=${POCKET_TEST:-0} file=${POCKET_REF_FILE:-none}"`, `[ -z "${POCKET_REF_FILE:-}" ] || cat "$POCKET_REF_FILE"`}

	plain := deployRunScript(d, deployRun{Project: slot, By: "Ana"}, "", commands)
	if strings.Contains(plain, "POCKET_AUTO=") || strings.Contains(plain, "POCKET_REF_FILE=") || !strings.Contains(plain, "export POCKET_BRANCH='as-8-memory'\n") ||
		!strings.Contains(plain, "export POCKET_DEPLOYED_BY='Ana'\n") {
		t.Fatalf("plain run script:\n%s", plain)
	}
	script := deployRunScript(d, deployRun{Project: slot, By: "Ana", Test: true, Auto: true, RefFile: true}, "", commands)
	for _, want := range []string{"export POCKET_AUTO='1'\n", "export POCKET_TEST='1'\n", `export POCKET_REF_FILE="$HOME/.pocket-ai/deploys/github.com-o-r/ref.md"` + "\n"} {
		if !strings.Contains(script, want) {
			t.Fatalf("run script lacks %q:\n%s", want, script)
		}
	}

	// the text is cut at 64 KB, between characters; nothing in it = no file
	if got := deployRefText(strings.Repeat("ž", 40000)); len(got) > deployRefMax || len(got) < deployRefMax-2 || !utf8.ValidString(got) {
		t.Fatalf("cut text: %d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if deployRefText(" \n\t") != "" || deployRefText("a\x00b") != "ab" {
		t.Fatal("deployRefText")
	}

	runIt := func(id, script, hasRef string) string {
		t.Helper()
		if m := kv(mustSh(t, wtDeployStart, deployDir(slot), id, script, hasRef)); m["started"] == "" {
			t.Fatalf("start: %v", m)
		}
		for i := 0; i < 100; i++ {
			head, body, _ := strings.Cut(mustSh(t, wtDeployPoll, deployDir(slot), id), "@@log\n")
			if m := kv(head); m["exit"] != "" {
				if m["exit"] != "0" {
					t.Fatalf("run %s failed: %v %q", id, m, body)
				}
				return body
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("run %s did not finish", id)
		return ""
	}
	// any content survives: quotes, $, backticks, lines, other alphabets, 64 KB of it
	text := "# AS-8: Memory for all users\n\nIt's \"done\" when `$HOME` isn't expanded, $(nothing runs) and 100% stays.\n\\n stays two characters. Ćao, 日本語.\n" +
		strings.Repeat("- [ ] a long list of what done means\n", 1700)
	text = deployRefText(text)
	if len(text) < 60000 {
		t.Fatalf("the text should be near the limit: %d", len(text))
	}
	if _, errOut, err := shOnInput(context.Background(), nil, 20*time.Second, strings.NewReader(text), wtDeployRef, deployDir(slot)); err != nil {
		t.Fatal(err, errOut)
	}
	refFile := filepath.Join(home, ".pocket-ai", "deploys", deployDir(slot), "ref.md")
	if _, err := os.Stat(refFile); err == nil {
		t.Fatal("the text took its place before the start")
	}
	log := runIt("41", script, "1")
	if want := "auto=1 test=1 file=" + refFile + "\n" + text; log != want {
		t.Fatalf("log: %q…", log[:min(len(log), 300)])
	}
	if b, err := os.ReadFile(refFile); err != nil || string(b) != text {
		t.Fatalf("ref.md: %d bytes, %v", len(b), err)
	}
	// the next run without a text: the old one is gone, nothing is exported
	if log := runIt("42", plain, "0"); log != "auto=0 test=0 file=none\n" {
		t.Fatalf("log without a text: %q", log)
	}
	if _, err := os.Stat(refFile); err == nil {
		t.Fatal("a stale ref.md was left")
	}
	// told there is a text when none was sent: the start says so
	if out, errOut, err := shOn(context.Background(), nil, 20*time.Second, wtDeployStart, deployDir(slot), "43", script, "1"); err == nil || !strings.Contains(errOut, "item's text") {
		t.Fatalf("start without the text: %q %q %v", out, errOut, err)
	}
}

// The watcher keeps the result of a finished run, whatever its status.
func TestDeployWatchResult(t *testing.T) {
	s, h, _ := testServer(t)
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	_, u := person(t, s, h, "ana@x", "member", true)
	const slot = "github.com/o/watch"
	d := &store.Deploy{UserID: u.ID, Project: slot, Branch: "as-8", Status: "running", Note: testNote, URL: "https://staging.example.org"}
	if err := s.store.CreateDeploy(ctx, d); err != nil {
		t.Fatal(err)
	}
	// a long result (more than the 60 KB of log kept while it runs), then the report's address; exit 1
	result := `{"v":1,"outcome":"failed","label":"Failed","reason":"2 of 4 checks failed","deployed":true,"dir":"/work/uitest-runs/x","summary":["` + strings.Repeat("s", 61000) + `"]}`
	resultFile := filepath.Join(t.TempDir(), "result.json")
	if err := os.WriteFile(resultFile, []byte(result), 0o644); err != nil {
		t.Fatal(err)
	}
	script := deployRunScript(d, deployRun{Project: slot, By: "Ana", Test: true}, "", []string{
		`echo "running checks"`, `echo "! 2 of 4 checks failed"`, `printf 'pocket-result: %s\n' "$(cat ` + deployQuote(resultFile) + `)"`,
		`echo https://uitest.example.org/x/`, `exit 1`})
	if m := kv(mustSh(t, wtDeployStart, deployDir(slot), strconv.FormatInt(d.ID, 10), script, "0")); m["started"] == "" {
		t.Fatalf("start: %v", m)
	}
	s.watchDeploy(d)
	var got *store.Deploy
	for i := 0; i < 100; i++ {
		time.Sleep(200 * time.Millisecond)
		if got, _ = s.store.GetDeploy(ctx, d.ID); got != nil && got.Status != "running" {
			break
		}
	}
	if got == nil || got.Status != "failed" {
		t.Fatalf("not finished: %+v", got)
	}
	if string(got.Result) != result || got.Outcome() != "failed" {
		t.Fatalf("result: %d bytes, outcome %q", len(got.Result), got.Outcome())
	}
	if got.Error != "the UI test failed (exit 1): 2 of 4 checks failed" {
		t.Fatalf("error: %q", got.Error)
	}
	if got.URL != "https://uitest.example.org/x/" {
		t.Fatalf("url: %q", got.URL)
	}
	if len(got.Log) > deployLogKeep || !strings.HasSuffix(got.Log, "https://uitest.example.org/x/\n") {
		t.Fatalf("log kept: %d bytes", len(got.Log))
	}
	if deployReportDir(got) != "/work/uitest-runs/x" {
		t.Fatalf("dir: %q", deployReportDir(got))
	}
}
