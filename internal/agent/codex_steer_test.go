package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// codexSteerFixture is a protocol fixture, not a model run: an app-server
// whose turn spawns a sub-agent (its turn starts and ends on the same
// connection) and whose turn/steer answers as the scenario says. Every call
// is written to calls.log.
func codexSteerFixture(t *testing.T, scenario string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "codex")
	log := filepath.Join(dir, "calls.log")
	script := `#!/usr/bin/env python3
import sys,json
scenario=` + "'" + scenario + "'" + `
log=open(` + "'" + log + "'" + `,'a')
def note(method, params): print(json.dumps({'method':method,'params':params}),flush=True)
turns=0
for line in sys.stdin:
 m=json.loads(line)
 if 'id' not in m: continue
 method=m['method']; p=m.get('params',{})
 log.write(method+' '+str(p.get('expectedTurnId',''))+'\n'); log.flush()
 err=None; result={}
 if method=='initialize': pass
 elif method=='thread/start': result={'thread':{'id':'main'}}
 elif method=='turn/start':
  turns+=1; result={'turn':{'id':'T%d'%turns}}
 elif method=='turn/steer':
  if scenario=='idle': err='no active turn to steer'
  elif p.get('expectedTurnId')!='T1': err='expected active turn id \x60%s\x60 but found \x60T1\x60'%p.get('expectedTurnId')
  else: result={'turnId':'T1'}
 else: err='unexpected '+method
 if err: print(json.dumps({'id':m['id'],'error':{'code':-32600,'message':err}}),flush=True)
 else: print(json.dumps({'id':m['id'],'result':result}),flush=True)
 if method=='turn/start' and turns==1:
  note('turn/started',{'threadId':'main','turn':{'id':'T1'}})
  note('turn/started',{'threadId':'child','turn':{'id':'C1'}})
  note('thread/tokenUsage/updated',{'threadId':'child','tokenUsage':{'total':{'inputTokens':1,'outputTokens':1},'last':{}}})
  note('turn/completed',{'threadId':'child','turn':{'id':'C1','status':'completed'}})
  if scenario=='mismatch': note('turn/started',{'threadId':'child','turn':{'id':'C2'}})
 elif method=='turn/start':
  note('turn/started',{'threadId':'main','turn':{'id':'T%d'%turns}})
  note('turn/completed',{'threadId':'main','turn':{'id':'T%d'%turns,'status':'completed'}})
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func codexCalls(t *testing.T, log string) string {
	t.Helper()
	b, _ := os.ReadFile(log)
	return strings.TrimSpace(string(b))
}

// A sub-agent's turn ending is not this conversation's turn ending, and Send
// now on a turn Codex already finished (its end missed) starts the next turn
// instead of failing with "no active turn to steer".
func TestCodexSubagentTurnAndSteerOnAFinishedTurn(t *testing.T) {
	bin, log := codexSteerFixture(t, "idle")
	sink := newRec()
	sess, err := StartCodex(t.Context(), Options{Bin: bin, Cwd: t.TempDir()}, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if err := sess.Send(Input{Text: "work"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	sink.mu.Lock()
	n := len(sink.turns)
	sink.mu.Unlock()
	if n != 0 {
		t.Fatalf("the sub-agent's turn/completed ended the conversation's turn: %+v", sink.turns)
	}
	if err := sess.Send(Input{Text: "now"}); err != nil {
		t.Fatalf("Send now on a turn Codex had ended: %v", err)
	}
	sink.wait(t, func() bool { return len(sink.turns) == 1 })
	if sink.turns[0].ID != "T2" {
		t.Fatalf("turn %+v, want the new turn T2", sink.turns[0])
	}
	if got := codexCalls(t, log); !strings.HasSuffix(got, "turn/steer T1\nturn/start") {
		t.Fatalf("calls:\n%s", got)
	}
}

// A steer naming the wrong turn learns the running one from Codex's answer.
func TestCodexSteerLearnsTheRunningTurn(t *testing.T) {
	bin, log := codexSteerFixture(t, "mismatch")
	sink := newRec()
	sess, err := StartCodex(t.Context(), Options{Bin: bin, Cwd: t.TempDir()}, sink)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	if err := sess.Send(Input{Text: "work"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	cs := sess.(*codexSession)
	cs.mu.Lock()
	cs.turnID = "stale" // e.g. a held app-server taken back before the replay named it
	cs.mu.Unlock()
	if err := sess.Send(Input{Text: "now"}); err != nil {
		t.Fatalf("steer: %v", err)
	}
	if got := codexCalls(t, log); !strings.HasSuffix(got, "turn/steer stale\nturn/steer T1") {
		t.Fatalf("calls:\n%s", got)
	}
}
