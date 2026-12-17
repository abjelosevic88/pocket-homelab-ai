# How Pocket AI talks to the CLIs

One live process per active thread, started on the first message and stopped after `IDLE_TIMEOUT`; the next
message starts a new process that resumes the same CLI session. Everything a process says is turned into
**items** (user, assistant, thinking, tool, todos, request, notice, turn) with a stable key per thread, stored in
SQLite and fanned out to the browser over SSE (`item` = insert/replace, `delta` = append text while streaming).

## Claude Code

`claude -p --input-format stream-json --output-format stream-json --verbose --include-partial-messages
--permission-prompt-tool stdio --permission-mode <mode> [--model] [--effort] [--resume <id> [--fork-session]]
[--append-system-prompt]` — the same control protocol the Claude Agent SDK uses:

- `control_request {subtype: initialize}` on start; `{subtype: interrupt}` for Stop.
- User messages are `{"type":"user","message":{"role":"user","content":[…image blocks…, text]}}`.
- `stream_event` lines stream text and thinking (`content_block_delta`); the final `assistant` message replaces
  the streamed block under the same key.
- `control_request {subtype: can_use_tool}` becomes a request card. The answer is a `control_response` with
  `behavior: allow` (+ `updatedPermissions` from the CLI's own suggestions for "allow for session") or
  `behavior: deny` with a message. `AskUserQuestion` is answered with `updatedInput.answers`; `ExitPlanMode` is the
  plan card.
- `result` ends the turn (`total_cost_usd` adds up per process, so each turn records the difference);
  `rate_limit_event` feeds the limits on the usage page.

## Codex

`codex app-server` (JSON-RPC over stdio): `initialize` → `thread/start` / `thread/resume` / `thread/fork` with the
cwd, approval policy and sandbox for the mode → `turn/start` with text + `localImage` inputs → `turn/interrupt`.
`item/started` / `item/completed` (agent messages, reasoning, command executions, file changes, MCP calls, web
searches) map to items; `item/*/delta` stream; `turn/plan/updated` is the to-do list; `thread/tokenUsage/updated`
and `account/rateLimits/updated` feed usage. Server requests `item/commandExecution/requestApproval`,
`item/fileChange/requestApproval`, `item/permissions/requestApproval` and `item/tool/requestUserInput` become
request cards. Notifications are dispatched off the reader goroutine so a handler can make calls (starting the next
queued turn from `turn/completed`).

History: Claude Code sessions are read from `~/.claude/projects/*/*.jsonl`; Codex threads come from
`thread/list` and `thread/read`.

Forks start fresh provider sessions; creating a fork never runs a CLI, reads its native session, or contacts
the remote host. `POST /threads/{id}/fork {after?: turnKey}` freezes curated text through the selected reply
(or the current timeline, including a partially streamed response). The new chat has a notice and its own
`Chat history.md` upload, not copied user/assistant/turn records. The first new user message automatically
includes that document as untrusted reference context. The upload survives restarts and deletion of the
original, and first-message rewind restores it without duplicating it. History retains the most recent
120 KB of chat text, document excerpts and finished-tool labels, with an omission marker when truncated;
raw tool output, thinking, queued/unsent prompts, todos, approvals and usage are excluded. Pictures are
represented by filenames/counts, not copied image data.

Forks also receive a work-scope instruction on every start/resume (local or remote). The user can explicitly
ask to continue earlier work; an unrelated question does not authorize resuming the original's jobs. Older
forks retain their existing native session and receive these scope instructions; they are not rewritten.
A fork can also go to the other CLI: the history is plain text, so a Codex chat continues in Claude Code and
the other way round. The UI forks to the same CLI and the copy's model menu lists both CLIs' models until the
first message (`PATCH /threads/{id} {provider}`); after that the chat keeps its CLI (409), because its session,
tools and cache belong to it. Model, effort, mode, speed and login then come from the person's defaults for
that CLI; the machine stays, with its default login folder.
Forks keep the selected folder/worktree, which can still be shared with the original: this does not create
filesystem or process isolation.

## Other machines (hosts)

A thread can run on another machine (`threads.host_id`, table `hosts`; 0 = this server). Pocket AI starts the
same command there over ssh — `ssh -T -o BatchMode=yes -o StrictHostKeyChecking=accept-new … <target> --
<command>` with this server's keys and `~/.ssh/config` — and both stdio protocols go through unchanged. The
remote command is a POSIX `sh` script sent as base64 (`exec /bin/sh -c 'eval "$(echo … | base64 -d)"'`), so the
remote login shell (bash, zsh, fish) never parses the prompt or flags; the script sources `/etc/profile` and
`~/.profile` quietly, puts the usual install folders on `PATH`, `cd`s into the thread's folder and `exec`s the CLI.
When the ssh link closes the CLI sees EOF and exits — Claude Code only after the turn it is in (see below).

- The remote's own login is used (no account switching); its rate-limit windows are ignored here.
- Pictures: Claude gets them inline as always; Codex gets `{"type":"image","url":"data:…"}` instead of
  `localImage` (the file is here).
- Folders (`/fs/dirs?host=`) and git (`/fs/git?host=`, `/fs/git/switch {host}`) run small scripts over ssh;
  git info is one round trip. Agents may start in any folder the ssh account can open (its permissions are the
  boundary); the listing also offers "places" — top-level folders the account owns or may write, such as
  `/work`, `/srv/<x>`, `/opt/<x>`, `/mnt/<x>` — as one-tap chips next to Home.
- Forking remote threads uses the same saved text snapshot as local threads, including forks at an earlier
  turn; it does not require ssh or a provider session. Rewind still uses the provider's native history on
  that machine. Log images and following the session from other tools depend on its remote session files.
- `POST /hosts/{id}/check` runs a probe: home, OS, hostname, `claude --version` + `claude auth status`,
  `codex --version` + `codex login status`. `GET /hosts/key` shows the public key for `authorized_keys`.
- Hosts belong to whoever added them (`hosts.user_id`, NULL = the box owner; deleted with their person). The
  owner's use this server's own keys and are managed by admins. Everyone else's (PEOPLE_DIR on) use a key
  Pocket AI makes in their folder (`home/.ssh/id_ed25519`; `GET /hosts/key` returns it with `own: true`), and
  ssh runs in their jail with `-F none` (or their `home/.ssh/config`), `-i` that key, `IdentitiesOnly`,
  no agent, their `known_hosts`, and no shared connection. List, edit, check, run and sign-in only ever reach
  the person's own hosts. Without PEOPLE_DIR everyone shares the admins' hosts, as before.

## After a restart (`internal/server/reconnect.go`)

A restart takes this server's agents down with the service; on another machine only the ssh link goes, and
Claude Code there may finish its turn. For each turn a restart cut off (`store.ResetRunning`), and once per
thread for a message to a Claude session active in the 24 h before the restart, Pocket AI looks at the
session's process (`sessions/<pid>.json` + `kill -0`, one ssh round trip that also reads the log):

- **Still working:** reconnected (`threads.reattached`, status running). The log is read every 4 s from the
  cut-off turn's prompt on; items Pocket AI already showed are not repeated (tool calls by key, messages by
  text), cut tools get their output. Messages wait (`holds`), the 409 for sessions run elsewhere does not apply,
  Stop SIGTERMs the process. Done (idle or gone): an idle leftover that Pocket AI started is ended, held messages
  go out.
- **Open but idle, Pocket AI's own** (its turn was over, but background work such as a waiter on a lane may still
  run and act on its own): its output is caught up, then it is ended with its process group and every process
  below it, and the message goes to a new process. Right after a restart every Claude conversation on another
  machine active in the last 24 h is looked at this way (`sweepLeftovers`, one probe each; a machine that does
  not answer is left to the next message), so such a leftover does not wait for someone to write.
- **Gone mid-turn:** Pocket AI sends "continue" itself (`u-auto-…`, by "Pocket AI"); not again within 30 min
  (then the notice asks the person). Codex on another machine whose rollout changed in the last minute gets a
  warning instead (no auto-continue: its app-server may still be writing).

## Worktrees

`worktrees` rows (owner, host, main checkout `repo`, `path`, `branch`, `base`, `base_sha`, status
active|archived, `setup` ''|running|ok|failed, `archive_ref`, `pr_url`) and `threads.worktree_id`; several threads
can share one. Git work is POSIX sh scripts in `internal/server/worktree_git.go`, run with `sh -c` here and over
ssh on hosts — the same code both ways, covered by `TestWorktreeLifecycle` against a real repository.

- **Where / names:** `~/.pocket-ai/worktrees/<repo>-<sha1(repo)[:6]>/<name>` (`WORKTREES_DIR` overrides locally).
  The name is the folder *and* the branch, from the prompt (`slugify`, ≤5 words) or typed; taken → `-2`, `-3`.
  Modes: new branch from a base (local branch, else `origin/<base>`), existing branch (remote-only → tracking
  branch), PR (`git fetch origin +pull/N/head:pr-N`, base from `gh pr view` when gh exists), existing worktree.
  A branch already checked out somewhere is refused with its folder (no silent `-1` fork like Paseo).
- **Setup:** effective config = repo file (`.pocket-ai.json`, else `paseo.json`: `worktree.setup|teardown|copy|base`,
  string or list) overridden per field by `repo_settings` (per host + repo, edited in the UI). Copy = untracked /
  ignored files matching `.env`, `.env.*`, `**/.env*`, `paseo.json`, `.pocket-ai.json` + configured patterns.
  Commands run `set -e` in the worktree with `POCKET_*` and Paseo's `PASEO_*` env (`ROOT_PATH`,
  `WORKTREE_PATH`, `BRANCH_NAME`, `WORKTREE_PORT`), streamed into the thread as a tool row. The thread's
  messages are held (`wtHolds`) until copy + setup finish; on failure they wait for "Run again" or "Continue".
  A restart marks running setups failed.
- **Status:** ahead/behind base, dirty count, upstream/unpushed, merge/rebase in progress, conflicts, commits.
  Merged = HEAD is in base, or every commit has a patch-equivalent in base (`git cherry`), or the PR is MERGED.
- **Merge into base:** refuses with uncommitted files; fast-forward when possible, else `git merge-tree
  --write-tree` + `commit-tree` (merge or squash). Where base is checked out it lands with `merge --ff-only`
  (git refuses rather than overwrite local changes), else `update-ref` with the old value. Conflicts → 409 with
  the files; the panel offers "Ask the agent to resolve". Options: push base, archive + delete branch.
- **Update from base:** `git merge`/`rebase` in the worktree, conflicts left for the agent, `abort` undoes.
- **Push / PR:** `git push -u` to the base's remote (origin); `gh pr create` when gh exists, else the forge's
  compare URL (GitHub, Gitea/Forgejo, GitLab).
- **Archive:** busy agents block it; idle ones stop; teardown runs (failure logged, not blocking); everything
  not ignored is committed with a temporary index into `refs/pocket-ai/archive/<id>`; `worktree remove --force`.
  Restore re-adds the worktree (branch, or recreated from the archive) and puts the uncommitted work back
  uncommitted, then setup runs again. Delete for good drops the ref (+ branch).
- **Other worktrees** (`git worktree list` of the person's repos that Pocket AI did not make, e.g. Paseo's):
  adopt (row with base from settings) or remove with the same backup under `refs/pocket-ai/removed/…`.

## Agents that start agents (`internal/server/agent_tools.go`)

Every coding conversation's Pocket tool endpoint (the loopback MCP server of
`preparePocketTools`, forwarded over ssh on other machines) also serves the
`pocket_agent_*` tools — even when the person has no app connection; Ask chats
don't get them.

- `pocket_agent_start` makes a new thread with `source = "agent"`,
  `source_ref = <parent id>`: Claude Code or Codex, any machine the owner may
  use, a folder or a new worktree. Defaults follow the parent (agent, model,
  login, machine, folder). The permission mode is never freer than the
  parent's (`modeLevel` ranks both CLIs' modes); `read_only` = Claude `plan` /
  Codex `read-only`. The start is a Pocket approval card (`approveChange`,
  shared with app changes): auto-approve rules (`ai` adds), away-mode deferral
  and "Always allow…" all apply. Limits: depth 2 (an agent's agent can't start
  more), 12 per conversation, 4 working at once.
- Report back: `agent_reports` (migration 0031) holds "this child owes its
  parent an answer". When the child's turn ends (TurnDone → `agentTurnDone`)
  and nobody is in `pocket_agent_wait` for it, its reply since its last
  message is posted to the parent as `<pocket-agent-report …>` (the timeline
  folds it), which wakes or queues behind the parent's turn. Its own
  "finished" push is skipped; the parent tells the person.
- `pocket_agent_wait` (≤600 s, under Codex's 660 s tool timeout) polls the
  children's state (`agentState`: starting / working / waiting_for_person /
  done / failed / stopped) and takes the report it hands over.
- `/handoff` and the panel commands (`/council`, `/brainstorm`, `/debate`,
  `/ask-all`, `/second-opinion`; `agent_commands.go`) are listed in the
  composer's "/" menu (group "Other agents") and expanded server-side in
  `postMessage`: the timeline keeps what was typed, the agent gets the brief.
  The web app catches the panel commands before they are sent and opens the
  panel's start sheet instead; other clients let the agent start the panel
  with `pocket_panel_start`.
- UI: the parent shows an "N agents" chip above the composer / in the run bar;
  a child shows "Started by …"; the sidebar nests children under their parent.
- Other conversations: send/read/wait/stop also take any of the same
  person's coding conversations (`agentTarget`; `pocket_agent_list` scope
  `all`). Reading and waiting are free; sending to or stopping one the agent
  did not start is an approval card (app `ai`, kind `change`) showing that
  conversation's permissions. Its answer comes back the same way
  (`agent_reports` is keyed by the receiving conversation, whatever its
  source; `TakeReportFrom` only takes a report owed to the caller).
- Heartbeats (`heartbeats.go`, migration 0032): `pocket_agent_heartbeat_create`
  (approval card) stores a prompt + schedule spec (`ParseSpec`, ≥5 min apart,
  ≤5 per conversation, ends after a week by default). `scheduleLoop` →
  `runHeartbeats` posts due ones as `<pocket-heartbeat id spec>` into the
  conversation, skipping a beat while it is busy; archived/ended/used-up ones
  are dropped. `GET/DELETE /threads/{id}/heartbeats[/{hid}]`, chip in the thread.

## Schedules

A schedule creates a thread with the prompt plus an instruction to begin the final answer with `OK: …` or
`ATTENTION: …`; the first line decides `last_status` (anything else counts as attention) and whether to notify.
Specs: `every 30m`, `hourly`, `daily 08:00`, `weekdays 08:00`, `weekly mon,thu 08:00`, or five-field cron.

## Conversations other apps prepare (Core link `threads:write`)

Another Pocket app (Pocket Projects: "Investigate AS-2 in the code") acts for a person through a Pocket Core link with the `threads:write` scope (offered in the manifest, switched on by the admin in Core). It can only leave a **draft**: the person opens it, reads (and may edit) the prompt and presses send. The person must be allowed to run agents (admin or `can_run`).

App side (Bearer `pcx_…`, audience `ai`, delegated, scope `threads:write`; `internal/server/link_threads.go`):

- `GET /api/v1/link/agent-options` → `{providers:[{id,name,available,error,models:[{id,name,efforts}],efforts,modes:[{id,name,description}],readonly_mode,default_model,default_effort,default_mode,default_account_id}], accounts:[{id,provider,label,signed_in}], workspaces:[{name,path}], default_provider, home, roots}`. Account 0 is the server's own login; `readonly_mode` is `plan` (Claude) / `read-only` (Codex).
- `POST /api/v1/link/drafts` `{provider?, account_id?, model?, effort?, mode?, cwd, title, text, system?, source, ref, ref_url?, ref_label?}` → 201 `{id, url}` (`url` = `BASE_URL/?draft=<id>`). `cwd` (absolute or `~/…`) must exist inside ROOTS; `system` ≤ 64 KB is hidden context.
- `files: [{name, data}]` on `POST /api/v1/link/drafts` (base64, ≤8, ≤`UPLOAD_MAX_MB` each): stored as the person's uploads (pictures as pictures, PDFs/documents as extracted text); the response lists `files: [{name, ok, error}]`. They go with the first message; the draft page shows them, each removable (`draft_uploads` on start = the ones kept, absent = all).
- `POST /api/v1/link/threads/{draft_id}/unlink` takes a conversation off the app's item (the thread stays); `DELETE /api/v1/link/threads/{draft_id}` deletes the thread (stopping its agent) and the draft. Only for drafts the calling app made (`source` = the acting app's Core slug), else 404; an unsent draft's files go with it.
- `GET /api/v1/link/threads?source=&ref=` → `[{draft_id, thread_id, title, status, url, created_at, updated_at}]`, the person's own only, newest first; `status` is `draft` until sent, then the thread's (`idle|running|waiting|error`), `deleted` when the thread is gone.
- Deploys (`internal/server/link_deploy.go`): a project (`gitProjectID` of the caller's `host_id` + `cwd`) keeps one deploy setup, `{host_id, dir, run[], url, current?}` (`repo_settings` host -1, repo `deploy:<project>`), and ONE slot: the newest deploy is what runs on the target. `GET /api/v1/link/deploy?host_id=&cwd=&source=&ref=&branch=` → `{project, repo, configured, config, host_name, branches:[{branch, sha, ahead (-1 = not on origin), dirty, path, subject, committed_at}], latest, current, live:{checked, now, live}}` — branches = the item's conversations' worktrees and folders' branches, `branch`, and any branch named after `ref` (the repo's default/main left out); `current` = last good deploy, `live` asks the target's `current` command (first word = commit or branch, cached 15 s). `PUT /api/v1/link/deploy/config {host_id, cwd, config|null}`. `POST /api/v1/link/deploys {host_id, cwd, source, ref, branch}` pushes the branch when origin lacks commits of it (refuses diverged), then starts `run` on the target detached (`~/.pocket-ai/deploys/<project>/`: run.sh, wrap.sh, pid, log, exit; `systemd-run --user` when there is a user manager, else setsid/nohup — it outlives ssh and a Pocket AI restart) with `POCKET_BRANCH/SHA/REF/SOURCE/PROJECT/DEPLOY_ID/DEPLOYED_BY`; 409 while one runs. A watcher polls every 3 s (started again lazily after a restart when anyone reads it); a last log line that is just a URL becomes the deploy's url. `GET /api/v1/link/deploys/{id}`: others' deploys come without the log. **A run's result (UI tests):** `POST /api/v1/link/deploys` also takes `ref_text` (the item as markdown, cut at 64 KB: sent ahead over stdin as `ref.new`, taken by the start as `ref.md` in the slot's state folder, `POCKET_REF_FILE` = its full path; without it a stale `ref.md` is removed) and `auto` (`POCKET_AUTO=1`). A run may print ONE line `pocket-result: {…}` among the last of its log (`{v, outcome: passed|look|failed|skipped, label, reason, deployed, lane, dir, summary[], criteria[], screens[], counts}`); when the run ends (any status) the last such line, if it is a JSON object ≤ 64 KB, is stored (`deploys.result`, migration 0049) and every deploy answer carries `result` (the object or null) and `outcome` (its outcome, `""` without one). The final poll reads 200 KB of the log so a long line comes whole; 60 KB are kept. Status stays the exit code's; `failureReason` skips the line. `current` (`LastGoodDeploy`) leaves out ok runs whose result says `deployed: false` or `outcome: "skipped"`: they did not change what runs there. `GET /api/v1/link/deploys/{id}/file?path=` (`link_deploy_result.go`) returns a file of the folder the result names (`dir`, absolute) from the deploy's machine: `path` relative without `..` (empty or ending in `/` = `index.html`), links that leave the folder refused there (`realpath`), plain files ≤ 25 MB (413), type by extension, `nosniff` + `Content-Security-Policy: sandbox` on everything, 404 without a result/dir/file, 502 when the machine can't be reached; read files are kept in memory 15 minutes (≤ 200 files / 64 MB). **Per person (own staging box):** a person may keep their own setup (`deploy:<project>@<user id>`, `PUT …/config {…, scope:"mine"}`, null = back to the shared one); it wins for them and is a slot of its own (`deploys.project` = `<project>@<id>`, target folder, caches). Answers carry `mine`, `shared` and `own` (`{config, host_name}` or null). The shared setup runs on its machine for anyone with `can_run` (fixed commands, their branch) even when they may not run agents there; only someone who may use its machine can change or remove it.

Person side (session): `GET /api/v1/drafts/{id}` (owner only), `POST /api/v1/drafts/{id}/start` (what the composer has; empty fields fall back to the draft; 409 `{thread_id}` once started) → thread with `source` `link:<app>`, `source_ref` = ref. `GET /api/v1/threads/{id}/context` → `{source, ref, ref_url, ref_label}` for the header chip.

Attaching after the fact (`internal/server/projects_attach.go`, Core link `projects:read`): `GET /api/v1/projects-issues?q=` → `{workspace, issues:[{ref, identifier, title, state_type}]}` searches the workspace open to Pocket AI in Projects (open issues latest first without `q`; a connected workspace's refs are `host/ATH-12`, asked with `X-Pocket-Source: mcp` + `X-Pocket-Workspace`). `POST /api/v1/threads/{id}/attach {ref}` (owner) checks the issue exists, drops any earlier Projects link of the thread, and records a used draft with the thread plus `thread_context` (unpinned, no `system`): the issue's `GET /link/threads` lists it and `/projects-link` groups it, exactly like one the issue started. `DELETE …/attach` removes drafts, context and (for `link:projects` threads) `source_ref`. Both leave a turn note for the agent's next message.

The draft's `system` is stored in `thread_context` and appended to the system prompt on every start and resume (Claude `--append-system-prompt`, Codex `developerInstructions`). The first start happens inside `createThread`, before the thread id is known to the handler, so the draft is handed over through an in-process map keyed by person/source/ref under a mutex.

## Chats other apps start about an item (Core link `chats:write`)

A lighter link than `threads:write`: an app (Pocket Bookshelf: "Ask about this book") starts an **Ask** chat about one of the person's items — Claude with their Pocket tools, no folder, no coding agent — and it runs right away. Running agents is not required (Ask never is). The person needs an Ask connection (Core → Ask, once). `internal/server/link_chats.go`; Bearer `pcx_…`, audience `ai`, delegated, scope `chats:write`, with the app's Core slug.

- `POST /api/v1/link/chats` `{text, title, url, context?, name?, model?: sonnet|opus|haiku, no_memory?}` → 201 `{id, title, status, preview, model, url, created_at, updated_at}`. `url` is the item's address (http/https) and identifies it; `context` (≤ 16 KB) reaches the agent as the item's untrusted details (the Ask context's `selection`). The chat is named `<title> · <name or question>`.
- `GET /api/v1/link/chats?url=<item address>` → the person's chats about that item started by the calling app, newest activity first (archived ones left out), same shape. `status` is idle / running / waiting / error.

The app shows a chat in its own page with `<BASE_URL>/t/<id>?embed=1&links=1` in a frame. A native app may load that URL at the top level of a web view that has a `pocketAI` script message handler: the page then counts as embedded and posts to the handler what it would post to a framing page (`{type: 'pocket-ai', path, thread_id, status}`, `{link}`).

## Panels (one question, several models)

- `panels.go` is the engine, `panels_kinds.go` the built-in kinds and what
  participants are told, `panels_api.go` the HTTP API, `panels_tools.go` the
  `pocket_panel_*` tools. Tables: `panels`, `panel_seats`, `panel_answers`,
  `panel_lineups`, `panel_recipes` (migration 0037).
- The server runs the steps itself; no agent orchestrates. A kind is a list of
  steps (`store.PanelStage`): who answers (`all` participants or the `chair`),
  what of the earlier steps they are shown (`others`, `all`, `everything`),
  the instructions, and the depth it runs from (quick 0, standard 1, deep 2).
  A person's own kinds (`panel_recipes`) have the same shape.
- Every participant is a thread (source `panel`, source_ref = the panel) in a
  read-only mode on the login picked for it: `createThread` for its first
  step, `postMessage` for the later ones, so it keeps its own context. These
  threads are in no list (`ListThreads` leaves them out, `publishThread` does
  not send them to the person's lists, they do not notify); the panel page
  links to them.
- A step: send it to whoever has not got it (`panel_seats.asked`), poll
  `agentState` until each finished, keep `LastReply` in `panel_answers`.
  One that fails, is stopped, writes nothing or runs past the step's time
  limit is out of the panel, with the reason. The first step needs the kind's
  quorum of answers, else the panel fails and says who dropped out. A summary
  writer that fails is replaced once by another model of the panel.
- Refine: the summary writer is an editor that rewrites the material between
  rounds of verdicts; a step with `sees: revision` hands the participants the
  editor's latest text. Every step but the last one of the summary writer is
  a tab on the panel's page.
- Versions (`panel_versions.go`, migration 0039): a Refine panel keeps every
  version of its text in `panel_versions` (original, rewrite, chat, edit,
  restore); the newest is the current one and the panel's `result`. An
  editor's answer is split at `--- end of the version ---` into the version
  and its notes. Another round appends two steps to the panel's own steps and
  runs it again; the chat with the editor posts to the editor's thread and a
  watcher files the reply, a proposed version waiting to be taken.
  `EditorKnows` says which version the editor last wrote or was handed, so it
  is told the current one when that differs.
- Referring to a plan elsewhere: a message with a link to `/panels/{id}` gets
  the current version appended for the agent (`panelRefNote`, in
  `withMemory`), `@panels #name` in the composer inserts such a link, and
  `pocket_panel_read` finds a panel by words from its name.
- Blindness: participants are labelled A, B, C. Later steps and the summary
  writer get the answers as "Participant A" and so on; `revealNames` puts the
  models' names into the summary afterwards.
- Where a panel stands is in the database (`stage`, `asked`, answers), so
  `resumePanels` picks running ones up after a restart.
- Quota: a participant whose login's plan limit is used up (`loginUsed`) is
  left out at the start; the start sheet shows each login's use.
- Best of N (`build`): participants get a new worktree each and a writing
  mode (`panelBuildMode`); the judge is read-only in the project folder and
  is told each worktree's folder and branch.
- Started from a conversation, a panel can report back: `<pocket-panel-report>`
  posted to it when it ends, unless `pocket_panel_wait` is waiting for it.
