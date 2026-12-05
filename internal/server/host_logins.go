package server

// Sign-ins on other machines: a thread on a Server (hosts.go) runs on that
// machine's own Claude Code / Codex login (~/.claude, ~/.codex there). These
// show it next to the logins here and sign it in or out from the browser:
// the same `claude auth login` / `codex login --device-auth` as accounts.go,
// started over ssh.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/abjelosevic88/pocket-homelab-ai/internal/agent"
	"github.com/abjelosevic88/pocket-homelab-ai/internal/store"
)

func (s *Server) hostLoginRoutes(r chi.Router) {
	r.Get("/hosts/logins", s.handleHostLogins)
	r.Post("/hosts/{id}/login/{provider}", s.handleHostLoginStart)
	r.Get("/hosts/{id}/login/{provider}", s.handleHostLoginState)
	r.Post("/hosts/{id}/login/{provider}/code", s.handleHostLoginCode)
	r.Delete("/hosts/{id}/login/{provider}", s.handleHostLoginCancel)
	r.Post("/hosts/{id}/logout/{provider}", s.handleHostLogout)
	r.Post("/hosts/{id}/logins/{provider}", s.handleHostLoginAdd)
	r.Delete("/hosts/{id}/logins/{provider}", s.handleHostLoginRemove)
}

// hostLoginView is one login of one CLI on a machine: the default
// (~/.claude, ~/.codex) or another login folder there (~/.claude-max, made
// for a script that sets CLAUDE_CONFIG_DIR / CODEX_HOME).
type hostLoginView struct {
	HostID   int64  `json:"host_id"`
	Host     string `json:"host"`
	Target   string `json:"target"`
	Provider string `json:"provider"`
	Home     string `json:"home"` // its folder over there
	// Dir is the login folder a thread names to run on it (Thread.HostHome):
	// "" for the default one.
	Dir   string `json:"dir"`
	Label string `json:"label,omitempty"` // "claude-max"; "" for the default
	// Missing: the CLI cannot run there (not installed), so there is nothing to sign in.
	Missing bool `json:"missing,omitempty"`
	acctStatus
}

func hostLoginKey(id int64, provider, dir string) string {
	k := "h" + strconv.FormatInt(id, 10) + "/" + provider
	if dir != "" {
		k += "|" + dir
	}
	return k
}

// hostStatusScript prints the home folder, then for each CLI ($1 claude,
// $2 codex) whether it is there and its login folders: for Claude with
// `claude auth status` of each, for Codex with what its app-server says
// (agent.RemoteCodexSh). All of it in one ssh connection: the Codex folders
// are asked while the Claude ones are.
func hostStatusScript() string {
	return agent.RemoteHomesSh + agent.RemoteCodexSh() + agent.GUIBridge + `echo "home=$HOME"
codex=
if command -v "$2" >/dev/null 2>&1; then codex=1; codex_ask "$2"; fi
if p=$(command -v "$1" 2>/dev/null); then
  first=1
  homes claude | while IFS= read -r d; do
    echo "claude_home=$d"
    printf 'claude_status='
    # the default as the CLI finds it (CLAUDE_CONFIG_DIR set to ~/.claude
    # would read ~/.claude/.claude.json instead of ~/.claude.json)
    # another folder: its own sign-in, not a token the profile exports, read
    # in the Mac's GUI session (pocket-gui) where its Keychain entry opens,
    # as its conversations run
    if [ $first = 1 ]; then "$p" auth status; else ${g:+"$g" run --} env CLAUDE_CODE_OAUTH_TOKEN= CLAUDE_CONFIG_DIR="$d" "$p" auth status; fi 2>/dev/null </dev/null | tr -d '\n'; echo
    first=0
  done
else echo "claude_missing=1"; fi
if [ -n "$codex" ]; then codex_tell; else echo "codex_missing=1"; fi
# Antigravity CLI ($3, when there): its login folders, and who each is signed
# in as (the email its token file names; the token itself is not read out)
if command -v "$3" >/dev/null 2>&1; then
  homes antigravity | while IFS= read -r d; do
    echo "antigravity_home=$d"
    f="$d/$4"
    if [ -s "$f" ]; then echo "antigravity_email=$(sed -n 's/.*"id_token_email"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$f" | head -n 1)"; fi
  done
fi
`
}

// codexNoAnswer is a Codex login folder whose app-server said nothing.
const codexNoAnswer = "Codex did not answer there"

// parseCodexStatus reads the app-server's reply to account/read.
func parseCodexStatus(line string) acctStatus {
	var m struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &m); err != nil {
		return acctStatus{Error: "Codex answered something else: " + oneLine(line, 200)}
	}
	if m.Error != nil {
		return acctStatus{Error: oneLine(firstNonEmpty(m.Error.Message, codexNoAnswer), 300)}
	}
	email, plan, signedIn, err := agent.ParseCodexAccount(m.Result)
	if err != nil {
		return acctStatus{Error: "Codex answered something else: " + oneLine(line, 200)}
	}
	st := acctStatus{SignedIn: signedIn, Email: email, Plan: plan}
	if signedIn {
		st.ident = loginIdent("codex", email, plan)
	}
	return st
}

type hostLoginCache struct {
	at    time.Time
	views []hostLoginView
}

var (
	hostLoginsMu    sync.Mutex
	hostLoginsCache = map[int64]hostLoginCache{}
)

// hostLogins asks a machine about all of its logins (cached; after 10
// minutes the cached answer is still given while a fresh one is asked).
func (s *Server) hostLogins(ctx context.Context, h *store.Host, refresh bool) []hostLoginView {
	hostLoginsMu.Lock()
	c, ok := hostLoginsCache[h.ID]
	hostLoginsMu.Unlock()
	if ok && !refresh {
		if time.Since(c.at) >= 10*time.Minute {
			// the picker shows what was known; asking takes seconds (ssh and
			// the CLIs there), so it is done in the background for next time
			s.refreshHostLogins(h)
		}
		return append([]hostLoginView(nil), c.views...)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	now := time.Now()
	stamp := func(v *hostLoginView) {
		v.at, v.CheckedAt = now, store.FormatTime(now)
		v.Missing = strings.HasPrefix(v.Error, notInstalled)
	}
	base := func(provider, home string) hostLoginView {
		return hostLoginView{HostID: h.ID, Host: h.Name, Target: h.Target, Provider: provider, Home: home}
	}
	agy, _ := agent.ACPAgentByID("antigravity")
	res, errOut, err := remoteOf(h).Run(agent.StatusScript(ctx), 45*time.Second, hostStatusScript(), hostBin(h, "claude"), hostBin(h, "codex"), agy.Bin, agy.TokenFile)
	if err != nil && !strings.Contains(res, "home=") {
		msg := sshError(errOut, err)
		out := []hostLoginView{base("claude", "~/.claude"), base("codex", "~/.codex")}
		for i := range out {
			out[i].acctStatus = acctStatus{Error: msg}
			stamp(&out[i])
		}
		return out // not cached: the machine may be back in a minute
	}
	var claude, codex, antigravity []hostLoginView
	claudeMissing, codexMissing := false, false
	for _, line := range strings.Split(res, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "claude_home":
			claude = append(claude, base("claude", v))
		case "claude_status":
			if n := len(claude); n > 0 {
				claude[n-1].acctStatus = parseClaudeStatus([]byte(v), nil)
			}
		case "codex_home":
			codex = append(codex, base("codex", v))
			// until its answer comes (the script was cut short otherwise)
			codex[len(codex)-1].acctStatus = acctStatus{Error: codexNoAnswer}
		case "codex_status":
			if n := len(codex); n > 0 {
				codex[n-1].acctStatus = parseCodexStatus(v)
			}
		case "codex_error":
			if n := len(codex); n > 0 && v != "" {
				// the last lines of its stderr
				codex[n-1].acctStatus = acctStatus{Error: oneLine(stripANSI(v), 300)}
			}
		case "antigravity_home":
			antigravity = append(antigravity, base("antigravity", v))
		case "antigravity_email":
			if n := len(antigravity); n > 0 {
				antigravity[n-1].acctStatus = acctStatus{SignedIn: true, Email: v, Plan: agent.ACPPlan("antigravity", v)}
				if v != "" {
					antigravity[n-1].ident = loginIdent("antigravity", v, "")
				}
			}
		case "claude_missing":
			claudeMissing = true
		case "codex_missing":
			codexMissing = true
		}
	}
	if claudeMissing || len(claude) == 0 {
		v := base("claude", "~/.claude")
		if claudeMissing {
			v.acctStatus = acctStatus{Error: notInstalled + hostBin(h, "claude") + " is not on the PATH there"}
		}
		claude = []hostLoginView{v}
	}
	if codexMissing || len(codex) == 0 {
		v := base("codex", "~/.codex")
		if codexMissing {
			v.acctStatus = acctStatus{Error: notInstalled + hostBin(h, "codex") + " is not on the PATH there"}
		}
		codex = []hostLoginView{v}
	}
	var out []hostLoginView
	for _, group := range [][]hostLoginView{claude, codex, antigravity} {
		for i := range group {
			// the first of each CLI is the default login: threads name it ""
			if i != 0 {
				group[i].Dir, group[i].Label = group[i].Home, agent.HomeLabel(group[i].Home)
			}
			stamp(&group[i])
		}
		out = append(out, group...)
	}
	hostLoginsMu.Lock()
	hostLoginsCache[h.ID] = hostLoginCache{at: now, views: out}
	hostLoginsMu.Unlock()
	return append([]hostLoginView(nil), out...)
}

var hostLoginsRefreshing sync.Map // host id → a background ask is running

func (s *Server) refreshHostLogins(h *store.Host) {
	if _, busy := hostLoginsRefreshing.LoadOrStore(h.ID, true); busy {
		return
	}
	go func() {
		defer hostLoginsRefreshing.Delete(h.ID)
		s.hostLogins(s.rt.ctx, h, true)
	}()
}

const notInstalled = "Not installed: "

// forgetHostLogins drops what is known about a machine's logins and any
// sign-in there (it was changed or removed).
func (s *Server) forgetHostLogins(id int64) {
	hostLoginsMu.Lock()
	views := hostLoginsCache[id].views
	hostLoginsMu.Unlock()
	for _, p := range []string{"claude", "codex", "antigravity"} {
		s.cancelLogin(hostLoginKey(id, p, ""))
	}
	for _, v := range views {
		s.cancelLogin(hostLoginKey(id, v.Provider, v.Dir))
	}
	s.dropHostStatus(id)
}

func (s *Server) dropHostStatus(id int64) {
	hostLoginsMu.Lock()
	defer hostLoginsMu.Unlock()
	delete(hostLoginsCache, id)
}

// handleHostLogins lists the logins of the person's machines.
func (s *Server) handleHostLogins(w http.ResponseWriter, r *http.Request) {
	out := []hostLoginView{}
	list, err := s.hostsFor(r.Context(), userFrom(r.Context()))
	if err != nil {
		s.fail(w, err, "hosts")
		return
	}
	if only := r.URL.Query().Get("host"); only != "" { // one machine (the Add dialog asks fresh)
		var keep []*store.Host
		for _, h := range list {
			if strconv.FormatInt(h.ID, 10) == only {
				keep = append(keep, h)
			}
		}
		list = keep
	}
	res := make([][]hostLoginView, len(list))
	var wg sync.WaitGroup
	for i, h := range list {
		wg.Add(1)
		go func(i int, h *store.Host) {
			defer wg.Done()
			res[i] = s.hostLogins(r.Context(), h, queryBool(r, "refresh"))
		}(i, h)
	}
	wg.Wait()
	for _, v := range res {
		out = append(out, v...)
	}
	writeJSON(w, http.StatusOK, out)
}

// loginHost is the machine, CLI and login folder (?dir=, "" = the default)
// of a request, for someone who may run there.
func (s *Server) loginHost(w http.ResponseWriter, r *http.Request) (*store.Host, string, string) {
	provider := chi.URLParam(r, "provider")
	if ag, _ := agent.ACPAgentByID(provider); provider != "claude" && provider != "codex" && !ag.Logins {
		writeErr(w, http.StatusBadRequest, "that agent has no logins on machines")
		return nil, "", ""
	}
	id, _ := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if id <= 0 {
		writeErr(w, http.StatusNotFound, "that server is not set up in Pocket AI")
		return nil, "", ""
	}
	h, err := s.checkHostUse(r.Context(), userFrom(r.Context()), id)
	if err != nil {
		s.fail(w, err, "host")
		return nil, "", ""
	}
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	if dir != "" && !agent.ValidHostHome(provider, h.Info.Home, dir) {
		writeErr(w, http.StatusBadRequest, dir+" is not a "+provider+" login folder on "+h.Name)
		return nil, "", ""
	}
	return h, provider, dir
}

func (s *Server) handleHostLoginStart(w http.ResponseWriter, r *http.Request) {
	h, provider, dir := s.loginHost(w, r)
	if h == nil {
		return
	}
	key := hostLoginKey(h.ID, provider, dir)
	s.cancelLogin(key)
	if ag, ok := agent.ACPAgentByID(provider); ok && ag.TokenFile != "" {
		if bin, err := exec.LookPath(ag.Command()); err == nil {
			s.hostLoginViaServer(w, h, ag, bin, key, dir)
			return
		}
	}
	ctx, cancel := context.WithTimeout(s.rt.ctx, loginExpiry)
	bin, args := loginArgs(provider, hostBin(h, "claude"), hostBin(h, "codex"))
	if ag, ok := agent.ACPAgentByID(provider); ok {
		bin, args = hostBin(h, provider), ag.LoginCommand(dir) // agy acp --login [--gemini-dir …]
	}
	cmd, err := agent.Command(remoteOf(h), "", append(append([]string{}, loginEnv...), agent.HomeEnv(provider, dir)...), bin, args...)
	if err != nil {
		cancel()
		s.fail(w, err, "login")
		return
	}
	l, err := s.beginLogin(ctx, cancel, key, provider, cmd, func(ok bool) error {
		s.dropHostStatus(h.ID) // the next list asks the machine again
		go s.afterHostLogin(h.ID)
		if ag, isACP := agent.ACPAgentByID(provider); ok && isACP && ag.TokenFile != "" {
			// the CLI may keep it somewhere a run over ssh does not look
			// (agy on a Mac: the Keychain)
			if _, _, err := remoteOf(h).Run(agent.Repeatable(s.rt.ctx), 30*time.Second, `d=${1:-$HOME/$3}; [ -s "$d/$2" ]`, dir, ag.TokenFile, ag.LoginPrefix()); err != nil {
				return fmt.Errorf("%s signed in, but kept the sign-in where Pocket AI cannot use it over ssh. Use \"Copy sign-in from…\" in its ⋯ menu instead.", h.Name)
			}
		}
		return nil
	})
	if err != nil {
		s.fail(w, err, "login")
		return
	}
	s.log.Info("sign-in started on a server", "host", h.Name, "provider", provider, "login", firstNonEmpty(dir, "default"))
	writeJSON(w, http.StatusOK, l.waitStarted())
}

// hostLoginViaServer signs a login of a token-file agent (Antigravity) on a
// machine in through this server: the CLI here signs a throwaway folder in
// (the same Google page and pasted code), then its token is written into the
// machine's login folder, as Copy a sign-in does. On a Mac, agy run over ssh
// saves its sign-in in the Keychain but looks only in the file on every
// later run over ssh, so a sign-in made there never worked; signing in here
// also leaves the machine's own network out of it.
func (s *Server) hostLoginViaServer(w http.ResponseWriter, h *store.Host, ag agent.ACPAgent, bin, key, dir string) {
	tmp, err := os.MkdirTemp("", "pocket-"+ag.ID+"-login-")
	if err != nil {
		s.fail(w, err, "login")
		return
	}
	ctx, cancel := context.WithTimeout(s.rt.ctx, loginExpiry)
	// no session bus: the token goes to its file, never a keyring here
	env := append([]string{"DBUS_SESSION_BUS_ADDRESS="}, loginEnv...)
	cmd, err := agent.LocalCmd(ctx, tmp, env, bin, ag.LoginCommand(tmp)...)
	if err != nil {
		cancel()
		_ = os.RemoveAll(tmp)
		s.fail(w, err, "login")
		return
	}
	l, err := s.beginLogin(ctx, cancel, key, ag.ID, cmd, func(ok bool) error {
		defer os.RemoveAll(tmp)
		if !ok {
			return nil
		}
		token, rerr := os.ReadFile(filepath.Join(tmp, ag.TokenFile))
		if rerr != nil || len(strings.TrimSpace(string(token))) == 0 {
			return fmt.Errorf("%s signed in, but saved no sign-in Pocket AI could take to %s. Try again.", ag.Name, h.Name)
		}
		wctx, wcancel := context.WithTimeout(s.rt.ctx, time.Minute)
		defer wcancel()
		if _, errOut, werr := remoteOf(h).RunInput(wctx, 45*time.Second, strings.NewReader(string(token)), writeTokenScript, dir, ag.TokenFile, ag.LoginPrefix()); werr != nil {
			return fmt.Errorf("signed in, but could not save it on %s: %s", h.Name, oneLine(stripANSI(sshError(errOut, werr)), 300))
		}
		s.log.Info("signed in on a server", "host", h.Name, "provider", ag.ID, "login", firstNonEmpty(dir, "default"), "via", "this server")
		s.dropHostStatus(h.ID)
		s.afterHostLogin(h.ID)
		return nil
	})
	if err != nil {
		_ = os.RemoveAll(tmp)
		s.fail(w, err, "login")
		return
	}
	s.log.Info("sign-in started on a server", "host", h.Name, "provider", ag.ID, "login", firstNonEmpty(dir, "default"), "via", "this server")
	writeJSON(w, http.StatusOK, l.waitStarted())
}

// afterHostLogin looks at the machine again: its logins and the Servers
// check, which says "not signed in" until now.
func (s *Server) afterHostLogin(id int64) {
	ctx := s.rt.ctx
	h, err := s.host(ctx, id)
	if err != nil || h == nil {
		return
	}
	s.hostLogins(ctx, h, true)
	h.Info = s.checkHost(ctx, h)
	if s.store.UpdateHost(ctx, h) == nil {
		s.rt.publishHosts()
	}
	s.rt.publishAccounts()
}

func (s *Server) handleHostLoginState(w http.ResponseWriter, r *http.Request) {
	if h, p, dir := s.loginHost(w, r); h != nil {
		writeLoginState(w, r, s.login(hostLoginKey(h.ID, p, dir)))
	}
}

func (s *Server) handleHostLoginCode(w http.ResponseWriter, r *http.Request) {
	if h, p, dir := s.loginHost(w, r); h != nil {
		sendLoginCode(w, r, s.login(hostLoginKey(h.ID, p, dir)))
	}
}

func (s *Server) handleHostLoginCancel(w http.ResponseWriter, r *http.Request) {
	if h, p, dir := s.loginHost(w, r); h != nil {
		s.cancelLogin(hostLoginKey(h.ID, p, dir))
		w.WriteHeader(http.StatusNoContent)
	}
}

// hostAddLoginScript makes another login folder on a machine ($1 claude|codex,
// $2 its name, then what it shares with the default login: SharedSetup) and
// prints it. One that is already there is kept as it is (asked twice, or
// made by hand before): Pocket AI just signs it in.
const hostAddLoginScript = `p=$1; name=$2; shift 2
if [ "$p" = antigravity ]; then
  # Antigravity CLI: ~/.gemini-<name>, told to it with --gemini-dir
  d="$HOME/.gemini-$name"
  if [ -L "$d" ] || { [ -e "$d" ] && [ ! -d "$d" ]; }; then echo "$d is there already and is not a login folder" >&2; exit 4; fi
  [ -d "$d" ] || mkdir -m 700 "$d" || exit 3
  mkdir -p "$d/antigravity-cli" || exit 3
  printf '%s\n' "$d"; exit 0
fi
if [ "$p" = claude ]; then d0="${CLAUDE_CONFIG_DIR:-$HOME/.claude}"; else d0="${CODEX_HOME:-$HOME/.codex}"; fi
d="$HOME/.$p-$name"
if [ -L "$d" ] || { [ -e "$d" ] && [ ! -d "$d" ]; }; then echo "$d is there already and is not a login folder" >&2; exit 4; fi
[ -d "$d" ] || mkdir -m 700 "$d" || exit 3
for f in "$@"; do [ -e "$d0/$f" ] && [ ! -e "$d/$f" ] && [ ! -L "$d/$f" ] && ln -s "$d0/$f" "$d/$f"; done
# what tells Pocket AI it is a login folder (RemoteHomesSh) even before the sign-in
if [ "$p" = claude ]; then [ -e "$d/settings.json" ] || printf '{}\n' > "$d/settings.json"
else [ -e "$d/config.toml" ] || mkdir -p "$d/sessions"; fi
printf '%s\n' "$d"
`

// handleHostLoginAdd makes another login of a CLI on a machine
// (~/.claude-<name>) and answers it, for the sign-in that follows. Threads
// on the machine pick it next to the model.
func (s *Server) handleHostLoginAdd(w http.ResponseWriter, r *http.Request) {
	h, provider, _ := s.loginHost(w, r)
	if h == nil {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request")
		return
	}
	slug := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(oneLine(in.Name, 60)), "-"), "-")
	if len(slug) > 40 {
		slug = strings.Trim(slug[:40], "-")
	}
	if slug == "" {
		writeErr(w, http.StatusBadRequest, "give the login a name")
		return
	}
	out, errOut, err := remoteOf(h).Run(r.Context(), 45*time.Second, hostAddLoginScript, append([]string{provider, slug}, agent.SharedSetup[provider]...)...)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	dir := strings.TrimSpace(lines[len(lines)-1])
	if err != nil || !agent.ValidHostHome(provider, h.Info.Home, dir) {
		why := "it answered " + firstNonEmpty(strings.TrimSpace(out), "nothing")
		if err != nil {
			why = sshError(errOut, err)
		}
		writeErr(w, http.StatusBadGateway, "could not make the login on "+h.Name+": "+oneLine(stripANSI(why), 300))
		return
	}
	s.log.Info("login added on a server", "host", h.Name, "provider", provider, "login", dir)
	views := s.hostLogins(r.Context(), h, true)
	s.rt.publishAccounts()
	for _, v := range views {
		if v.Provider == provider && v.Dir == dir {
			writeJSON(w, http.StatusOK, v)
			return
		}
	}
	// the machine did not answer the check: what was made is enough to sign in
	writeJSON(w, http.StatusOK, hostLoginView{HostID: h.ID, Host: h.Name, Target: h.Target, Provider: provider, Home: dir, Dir: dir, Label: agent.HomeLabel(dir)})
}

// handleHostLogout signs a machine's own login out.
func (s *Server) handleHostLogout(w http.ResponseWriter, r *http.Request) {
	h, provider, dir := s.loginHost(w, r)
	if h == nil {
		return
	}
	script := `"$1" auth logout`
	if provider == "codex" {
		script = `"$1" logout`
	}
	var out, errOut string
	var err error
	if ag, ok := agent.ACPAgentByID(provider); ok {
		// signing out is forgetting the token of that login folder
		out, errOut, err = remoteOf(h).Run(r.Context(), 30*time.Second, `d=${1:-$HOME/`+ag.LoginPrefix()+`}; rm -f -- "$d/$2"`, dir, ag.TokenFile)
	} else {
		out, errOut, err = remoteOf(h).Run(r.Context(), 30*time.Second, inLogin(provider, dir, script+" </dev/null 2>&1"), hostBin(h, provider))
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "sign out failed: "+oneLine(stripANSI(firstNonEmpty(out, sshError(errOut, err))), 300))
		return
	}
	s.rt.stopHost(h.ID)
	s.afterHostLogin(h.ID)
	for _, v := range s.hostLogins(r.Context(), h, false) {
		if v.Provider == provider && v.Dir == dir {
			writeJSON(w, http.StatusOK, v)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// hostRemoveLoginScript moves a login folder ($1) out of the way, to
// ~/.pocket-ai/removed-logins/<name>-<time> where the login scan does not
// look, and prints where it went: the sign-in, history and settings in it
// are kept, and moving it back to ~ brings the login back. Its conversations
// still resume: remoteEnsureSession looks there when no login has them.
const hostRemoveLoginScript = `d=$1
[ -d "$d" ] && [ ! -L "$d" ] || { echo "$d is not there" >&2; exit 3; }
t="$HOME/.pocket-ai/removed-logins"
mkdir -p "$t" && chmod 700 "$HOME/.pocket-ai" "$t" || exit 3
n="${d##*/}"; n="$t/${n#.}-$(date +%Y%m%d-%H%M%S)"
mv "$d" "$n" && printf '%s\n' "$n"
`

// handleHostLoginRemove takes an extra login (?dir=, never the default) off
// a machine. Conversations that ran on it go back to the machine's default
// login; one working on it right now has to be stopped first.
func (s *Server) handleHostLoginRemove(w http.ResponseWriter, r *http.Request) {
	h, provider, dir := s.loginHost(w, r)
	if h == nil {
		return
	}
	if dir == "" {
		writeErr(w, http.StatusBadRequest, "the default login of "+h.Name+" cannot be removed: sign it out instead")
		return
	}
	ctx := r.Context()
	var busy int
	_ = s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM threads WHERE host_id = ? AND provider = ? AND host_home = ? AND status IN ('running', 'waiting')`, h.ID, provider, dir).Scan(&busy)
	if busy > 0 {
		writeErr(w, http.StatusConflict, "an agent is working on "+agent.HomeLabel(dir)+" on "+h.Name+": stop it first")
		return
	}
	s.cancelLogin(hostLoginKey(h.ID, provider, dir))
	out, errOut, err := remoteOf(h).Run(ctx, 45*time.Second, hostRemoveLoginScript, dir)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "could not remove the login on "+h.Name+": "+oneLine(stripANSI(sshError(errOut, err)), 300))
		return
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE threads SET host_home = '' WHERE host_id = ? AND provider = ? AND host_home = ?`, h.ID, provider, dir); err != nil {
		s.log.Warn("threads not moved off a removed login", "host", h.Name, "login", dir, "err", err)
	}
	moved := strings.TrimSpace(out)
	s.log.Info("login removed on a server", "host", h.Name, "provider", provider, "login", dir, "moved_to", moved)
	s.hostLogins(ctx, h, true)
	s.rt.publishAccounts()
	writeJSON(w, http.StatusOK, map[string]string{"moved_to": moved})
}
