# Pocket AI API

All endpoints live under `/api/v1`, take and return JSON, and need a session cookie
(`pai_session`), a bearer token (`Authorization: Bearer pai_…`) or a Pocket Core token.
Everything is strictly per person: another person's thread, recipe, schedule, workspace or
upload answers `404`. Starting agents needs `me.can_run` (admins always; members only when an
admin allowed it); otherwise run endpoints answer `403`.

Errors: `{"error": "message"}` with a 4xx/5xx status.

## Auth (same as every Pocket app)

| Method | Path | Notes |
|---|---|---|
| GET | `/auth/status` | `{setup_needed, oidc, oidc_name, auth_mode, title}` |
| POST | `/auth/setup` | first admin: `{email, name, password}` |
| POST | `/auth/login` | `{email, password}` |
| POST | `/auth/logout` | |
| GET | `/auth/me` | `User` + `can_run` |
| PUT | `/auth/me` | `{name, email, password, current_password}` |
| GET | `/auth/oidc/start?next=` | Sign in with Pocket Core |

`User`: `{id, email, name, username, role: "admin"|"member", can_run, created_at}`

## Providers

`GET /providers` →

```json
[{
  "id": "claude", "name": "Claude Code", "available": true, "version": "2.1.306",
  "error": "",
  "models": [{"id": "default", "name": "Default (recommended)", "description": "Opus 5.5 · …", "efforts": ["low","medium","high","xhigh","max"]}],
  "efforts": ["low","medium","high","xhigh","max"],
  "modes": [{"id": "default", "name": "Ask first", "description": "…"}],
  "default_model": "default", "default_effort": "high", "default_mode": "default",
  "account": "Claude Max · aleksandar@…"
}]
```

`speeds`: `[{id: "", name: "Standard", available: true}, {id: "fast" | "<codex tier>", name, description, available, note}]` —
models with `fast: true` can use the non-standard one. Claude's `fast` is Claude Code fast mode (opt-in via
`--settings {"fastMode":true}`; `available: false` with a `note` when the account cannot use it, e.g. extra usage
off). Codex speeds are the model's service tiers (`priority` = "Fast"). Threads, recipes, schedules and the
per-provider defaults carry `speed` (`""` = standard); `PATCH /threads/{id}` with `{speed}` resumes the session
at that speed.

Claude modes: `default` (asks before edits/commands), `acceptEdits`, `plan`, `auto`, `bypassPermissions`.
Codex modes: `untrusted` (asks for everything but reads), `on-request` (asks when it wants to leave the sandbox),
`full-access` (no sandbox, never asks), `read-only`.

## Accounts (more than one CLI login)

Each Claude Code / Codex login is a config folder of its own (`CLAUDE_CONFIG_DIR` / `CODEX_HOME`). Account `0`
is the server's own login (`~/.claude`, `~/.codex`) and has no row; added accounts live next to it
(`~/.claude-<name>`, `~/.codex-<name>`) and share its settings, skills, plugins (and Claude's MCP servers /
Codex's `config.toml`) through symlinks. Login, history and plan limits are per account.

`GET /accounts` → the logins the person may use (`?manage=1`: admins also see everyone's; `?refresh=1` asks
the CLIs again instead of the 10-minute cache):

```json
[{"id": 0, "provider": "claude", "label": "Server login", "home": "/home/me/.claude", "user_id": null, "default": true,
  "signed_in": true, "email": "me@…", "plan": "max", "checked_at": "…"},
 {"id": 3, "provider": "codex", "label": "Second Pro", "home": "/home/me/.codex-second-pro", "user_id": 2, "default": false,
  "signed_in": false}]
```

Admin only: `POST /accounts {provider, label, user_id?}` (creates the folder; `user_id` null = everyone who may
run agents), `PATCH /accounts/{id} {label?, user_id?}`, `DELETE /accounts/{id}` (threads continue on account 0;
the folder stays on disk), `POST /accounts/{id}/logout`.

Signing in from the browser: `POST /accounts/{id}/login` starts `claude auth login` / `codex login --device-auth`
and answers `{state, url, code, need_code}`. Claude: open `url`, then `POST /accounts/{id}/login/code {code}`
with the code the page shows. Codex: open `url` and type `code`; `GET /accounts/{id}/login?wait=1` long-polls
until `state` is `done` or `failed`. `DELETE /accounts/{id}/login` cancels.

Threads carry `account_id`; `POST /threads` takes it (default: the person's `account_id` in the provider
defaults). `PATCH /threads/{id} {account_id}` switches: the next turn runs on that login, the session file is
copied into its folder first (the newest copy wins), and a notice is added to the timeline. Plan limits are
keyed `claude` / `codex` for account 0 and `claude:3` for account 3 (with `label`, `account_id`). "On this
server", Today and Running now read every folder the person may use (`account_id` on each session).
The SSE stream sends `accounts` when the list or a sign-in changes.

Other machines (Servers) have logins of their own: `GET /hosts/logins[?host=&refresh=1]` lists each CLI's
default (`dir: ""`) and its other login folders there (`~/.claude-max`, `dir` = that path). `POST
/hosts/{id}/logins/{provider} {name}` makes another one (`~/.claude-<name>`, sharing the default's settings like
the accounts above; one already there is kept) and answers it; sign it in with `POST
/hosts/{id}/login/{provider}?dir=…` (then `/code`, as above). A thread on the machine switches with `PATCH
/threads/{id} {host_home: dir}`.

CLI versions: `GET /cli/latest[?refresh=1]` → `{versions: {claude, codex}, checked_at}`, the newest release of each
(npm `latest`, asked at most hourly). `POST /hosts/{id}/update/{claude|codex}` (id 0 = this server, admins; another
machine, whoever may manage it) runs the CLI's own `update` there (up to 5 minutes; 409 while one runs), checks the
machine again and answers `{ok, version, output, error?}`.

## Threads

`Thread`:

```json
{
  "id": "uuid", "title": "…", "provider": "claude"|"codex", "model": "…", "effort": "high", "mode": "default",
  "cwd": "/home/me/Conversations", "workspace_id": 1|null, "provider_session_id": "…",
  "status": "idle"|"running"|"waiting"|"error", "error": "",
  "pinned": false, "archived": false, "unread": false,
  "source": "web"|"recipe"|"schedule"|"import"|"api", "source_ref": "",
  "preview": "last assistant line…",
  "usage": {"input_tokens":0,"output_tokens":0,"cached_tokens":0,"cost_usd":0,"context_tokens":0,"context_window":0,"turns":0},
  "created_at": "…", "updated_at": "…", "activity_at": "…",
  "live": true, "pending": 0, "queued": 0,
  "owner_id": 1, "owner_name": "Alice",            // owner_name only when shared
  "shares": [{"user_id": 2, "name": "Bob", "role": "view"}]   // omitted when private; shared = read only
}
```

**Sharing.** A thread is private to the person who started it until they share it. `view` reads
along live (timeline, events, export); `chat` also sends messages, manages the queue, stops turns and
answers requests, and only works while the person may run agents. The agent keeps running on the
owner's login, folder and settings; PATCH, DELETE, fork and sharing stay the owner's (403 for
others, 404 for anyone it isn't shared with, admins included). `GET /threads` lists threads shared
with you after your own (`owner_id` ≠ you). Messages sent in a shared thread carry `by` / `by_id`.

Pocket app tools run on the apps of whoever sent the message a turn answers (the owner's saved memory
is only added to the owner's own messages). In a shared thread a change waits for that person
(`request.for_id` / `for`) and only they may answer it. Ask chats can be shared with `chat` to anyone
(no run permission needed; the sender needs Ask connected), and `/app-calls?thread=` shows each person
only their own calls.

`waiting` = the agent asked something (permission / question / plan) and waits for an answer.

| Method | Path | Body / query | Returns |
|---|---|---|---|
| GET | `/threads` | `?archived=1`, `?favorites=1` (pinned = favorites, archived or not), `?workspace=ID`, `?q=` (title filter) | `Thread[]` newest activity first, pinned first |
| POST | `/threads` | `{provider, model?, effort?, mode?, cwd?, workspace_id?, title?, text, upload_ids?: string[]}` | `Thread` (201); the first turn starts right away |
| GET | `/threads/{id}` | | `{thread: Thread, items: Item[]}` |
| PATCH | `/threads/{id}` | any of `{title, pinned, archived, model, effort, mode, provider}` | `Thread` — `provider` only before the first message (a fresh fork), with that CLI's defaults; 409 once the chat has started |
| DELETE | `/threads/{id}` | | 204 (stops the agent, deletes the timeline; the CLI's own session file stays) |
| POST | `/threads/{id}/messages` | `{text, upload_ids?: string[], send_now?: bool}` | `{queued: bool, thread: Thread}` — normally waits for the current turn; `send_now` prioritizes this message and interrupts the current turn, preserving older queued messages |
| DELETE | `/threads/{id}/queue` | | 204 — drop queued messages |
| POST | `/threads/{id}/queue/{key}/edit` | | `{text, uploads: Upload[]}` — takes your own queued message out for editing; 409 if it has already started sending |
| POST | `/threads/{id}/queue/{key}/now` | | 204 — sends this queued message next, interrupting the current turn |
| POST | `/threads/{id}/interrupt` | | 204 — stop the current turn |
| POST | `/threads/{id}/remote-control` | `{on}` | thread — Claude Remote Control on/off (owner, Claude only, not Ask). On keeps the process up (no idle stop), reattaches to the same claude.ai session after restarts; `remote_control: {state, url, error}` on the thread |
| POST | `/threads/{id}/requests/{requestId}` | `{decision: "allow"\|"allow_session"\|"deny", message?: string, answers?: {[questionId]: string[]}}` | 204 |
| POST | `/threads/{id}/read` | | 204 — clears `unread` |
| POST | `/threads/{id}/fork` | `{after?: turnKey, provider?: "claude"\|"codex"}` | `Thread` — an immediately frozen, independent agent session and attachment copy; active chats branch at their last finished reply, without inheriting live work, approvals or queued prompts; `provider` (the other CLI) forks across: model, effort, mode, speed and login then come from the person's defaults for that CLI |
| POST | `/threads/{id}/side-question` | `{question}` | `{question, answer, model, input_tokens, output_tokens, ms}` — owner only; a one-shot, tool-less answer on the person's app model (Settings → App defaults) from the same bounded text snapshot a fork carries. The running agent, its session, queue and history are untouched and the answer is not saved |
| GET | `/threads/{id}/export.md` | | Markdown transcript (download) |
| GET | `/threads/{id}/shares` | | owner only: `{shares: ThreadShare[], people: [{id, name, email, can_run}]}` (`can_run` is always false since 0.158.0) |
| PUT | `/threads/{id}/shares` | `{shares: [{user_id, role: "view"}]}` (the full list; `[]` = private again; `"chat"` from an older app is saved as `"view"`: only the owner sends messages) | `Thread` — people removed lose it at once, open views included |

### Item (timeline entry)

Every item has `{id, key, kind, created_at, updated_at}` plus fields by kind:

| kind | fields |
|---|---|
| `user` | `text`, `images?: [{id, name, url}]`, `queued?: true` |
| `assistant` | `text` (Markdown) |
| `thinking` | `text` |
| `tool` | `tool: {name, title, kind, input, output, status, exit_code?, diff?}` |
| `todos` | `todos: [{text, status: "pending"\|"in_progress"\|"completed"}]` |
| `request` | `request: Request` |
| `notice` | `text`, `level: "info"\|"warn"\|"error"` |
| `turn` | `turn: {ok, duration_ms, cost_usd, input_tokens, output_tokens, error?}` |

`tool.kind`: `bash` (input.command, output = stdout/stderr), `edit` / `write` (input.file_path, `diff` = unified diff
when known), `read`, `search` (grep/glob/web search), `web` (fetch), `task` (sub-agent), `mcp`, `other`.
`tool.status`: `running` | `done` | `error` | `denied`. `tool.title` is a one-line summary for the collapsed row
(e.g. `ls -la ~/caddy`, `Edit Caddyfile`).

`Request`:

```json
{
  "id": "…", "type": "permission"|"question"|"plan",
  "tool_name": "Bash", "title": "Run ls -la", "input": {…},
  "questions": [{"id": "q1", "header": "Auth", "question": "Which?", "multi": false,
                  "options": [{"label": "A", "description": "…"}], "other": true}],
  "plan": "markdown (type=plan)",
  "can_allow_session": true,
  "status": "pending"|"allowed"|"denied"|"answered"|"expired",
  "answer": {…}
}
```

### Live updates (Server-Sent Events)

`GET /threads/{id}/events` — one thread. Events:

- `item` — `Item` (insert or replace by `key`)
- `delta` — `{key, field: "text"|"output", text}`: append `text` to that field of the item with this key
- `thread` — `Thread` (status, usage, title, pending, queued changed)
- `ping` — every 20 s

While a thread's stream is open, Pocket AI also follows the CLI's own session log (Claude Code's `.jsonl`,
Codex through `codex app-server`), so a session driven from a terminal, another app or another device shows up live
on every open device, and opening a thread catches up on what was said elsewhere while it was closed. A thread
that is being driven elsewhere has `external: true` and `status: "running"`; `POST /threads/{id}/messages` answers
`409` until it is idle.

`GET /events` — everything of mine: `thread` events for all my threads (list badges, notifications),
`limits` events (`Limits`, below).

## Uploads (images for the prompt)

| Method | Path | Notes |
|---|---|---|
| POST | `/uploads` | `multipart/form-data`, field `file` (repeatable). Images up to 20 MB (png, jpeg, gif, webp, heic → converted is NOT done; heic is refused with a hint). Returns `Upload[]` |
| GET | `/uploads/{id}` | the file (auth; `Cache-Control: private`) |
| DELETE | `/uploads/{id}` | 204 (only when not yet sent) |

`Upload`: `{id, name, mime, size, url, created_at}`. Send them with `upload_ids` on `POST /threads` or
`POST /threads/{id}/messages`. Claude gets them as image blocks, Codex as local image paths.

## Workspaces

`Workspace`: `{id, name, path, color, sort_order, threads, created_at}`

| Method | Path | Notes |
|---|---|---|
| GET | `/workspaces` | |
| POST | `/workspaces` | `{name, path, color?}` — path must be an existing directory inside the allowed roots |
| PUT | `/workspaces/{id}` | |
| DELETE | `/workspaces/{id}` | threads keep their cwd |
| GET | `/fs/dirs?path=` | folder picker: `{path, parent, dirs: [{name, path, git: bool}], roots: string[]}` |
| GET | `/fs/project?path=&host=` | lightweight Git identity: `{repo, branch, project_id}`; `repo` is the main checkout, `project_id` matches SSH/HTTPS network origins across machines and omits credentials; no network origin gives an empty ID; non-Git folders return 400 |
| GET | `/remembered-folders?host=0` | personal, per-machine folder shortcuts: `{folders: [{path}], selected_path: string \| null}`, newest first, at most 12; null means no previous choice, empty string explicitly selects the machine default |
| POST | `/remembered-folders` | `{host_id: 0, path: "/absolute/folder"}` remembers/selects a folder and returns that machine's history; empty path selects the default without adding a shortcut; does not touch the filesystem or connect over SSH |
| DELETE | `/remembered-folders?host=0&path=...` | forgets only this person's shortcut and matching last choice; returns the remaining history; never removes the folder, workspace or chats |

## Recipes (saved prompts)

`Recipe`: `{id, name, prompt, icon, provider, model, effort, mode, cwd, pinned, sort_order, runs, created_at, updated_at}`

`prompt` may contain `{{name}}` placeholders; `POST /recipes/{id}/run` with `{vars: {name: "value"}}` fills them.

| Method | Path |
|---|---|
| GET | `/recipes` |
| POST | `/recipes` |
| PUT | `/recipes/{id}` |
| DELETE | `/recipes/{id}` |
| POST | `/recipes/{id}/run` → `Thread` |

`GET /recipes/suggestions` → starter recipes (`Recipe` without id) the UI can offer to add.

## Schedules

`Schedule`: `{id, name, prompt, provider, model, effort, mode, cwd, spec, notify, enabled, next_run_at, last_run_at,
last_thread_id, last_status, last_summary, created_at, updated_at}`

- `spec`: `every 30m` / `every 6h` / `daily 08:00` / `weekdays 08:00` / `weekly mon 08:00` / a 5-field cron line.
- `notify`: `always` | `attention` (only when the agent's reply starts with `ATTENTION`, or the run failed) | `never`.
- `last_status`: `running` | `ok` | `attention` | `failed`.

Scheduled prompts get an instruction appended: finish with a first line `OK: …` or `ATTENTION: …`.

| Method | Path |
|---|---|
| GET | `/schedules` |
| POST | `/schedules` (400 with a readable message when `spec` does not parse) |
| PUT | `/schedules/{id}` |
| DELETE | `/schedules/{id}` |
| POST | `/schedules/{id}/run` → `Thread` (run now) |
| GET | `/schedules/preview?spec=` → `{ok, next: [iso, iso, iso], error}` |

## Panels (one question, several models)

| | |
|---|---|
| `GET /panels` | the person's panels, newest first (participants, state, cost; no answers) |
| `GET /panels/options` | what the start sheet offers: `kinds` (with their steps), `depths`, `roles`, `lineups`, `own_kinds`, `logins` (every login a participant can run on, with `used` 0..1 of its plan limit, -1 = unknown), `suggested` participants |
| `POST /panels` | start one: `kind` (`ask`, `brainstorm`, `council`, `refine`, `debate`, `review`, `build`) or `recipe_id`, `question`, `material`, `depth` (`quick`, `standard`, `deep`), `seats` (`provider`, `model`, `effort`, `account_id` or `host_id` + `host_home`, `role`), `chair`, `cwd`, `host_id`, `from_thread_id`, `report`, `mode` (build: ``, `edit`, `auto`, `full`), `access` (what they may do without asking: `` only look, `auto`, `full`; left out = the default line-up's). `items` (`app`, `id`, `title`, `url`, `attachable`: things picked from other Pocket apps; a note's, document's or text file's text is read once and joins the material, the rest go in by title and link). Without `seats`: the default line-up |
| `GET /panels/{id}` | everything: `seats` (state, `activity`, `live` = what it is writing), `answers` per step, `result` |
| `POST /panels/{id}/stop` · `/again` | stop it; run it once more with the same settings |
| `POST /panels/{id}/continue` | start an ordinary conversation that carries the outcome (`text`, `provider`, `model`) |
| `GET /panels/{id}/export.md` | the whole panel as Markdown (`?download=1`) |
| `PATCH /panels/{id}` | rename it (`title`); a new panel gets a short name by itself |
| `DELETE /panels/{id}` | with its participants' conversations |
| `POST·PUT·DELETE /panels/lineups[/{id}]` | saved line-ups (`name`, `seats`, `chair`, `default`) |
| `POST·PUT·DELETE /panels/kinds[/{id}]` | the person's own kinds (`name`, `description`, `stages`) |
| `GET /threads/{id}/panels` | the panels started from a conversation |
| `POST /panels/{id}/versions` | a Refine panel: the person's own edit as the next version (`text`, `note`) |
| `POST /panels/{id}/versions/{n}/restore` | make version n the current one again (as a new version) |
| `POST /panels/{id}/rounds` | another round on the current version: verdicts, then a rewrite (`note`) |
| `POST /panels/{id}/chat` | say something to the panel's editor (`text`); its answer, with the version it proposes, comes in `chat` |
| `POST /panels/{id}/chat/{mid}/accept` | take a proposed version |
| `POST /panels/{id}/save` | write the current version as a Markdown file (`dir`, `name`, `replace`); 409 with `exists` when a different file is there |

A Refine panel's view has `versions` (oldest first; the last is the current one), `chat`, `chat_live` and `editor`. A message
that contains a link to `/panels/{id}` is handed that panel's current version (or outcome) for the agent; `GET /pocket/items?app=panels&q=`
finds panels by name for the composer's `@panels #…`.

Other Pocket apps, with a Core link token that has `panels:write`: `POST /api/v1/link/panels` (`kind`, `question`,
`material`, `depth`, `title`; the person's default line-up, no folder) and `GET /api/v1/link/panels/{id}` (`status`,
`step`, and `outcome` once `finished`).

The user event stream sends `panel` (`id`, `status`, `stage`, `from_thread_id`) whenever one moves on.

## History (sessions the CLIs already have on the server)

| Method | Path | Notes |
|---|---|---|
| GET | `/history?provider=claude\|codex&q=&limit=` | `[{provider, session_id, cwd, title, updated_at, messages, thread_id}]` — `thread_id` set when already imported |
| POST | `/history/import` | `{provider, session_id}` → `Thread` with the transcript loaded; sending a message resumes that CLI session |

Admins and members with `can_run` only (these are the server user's files).

## Search

`GET /search?q=` → `[{thread_id, title, provider, snippet, item_key, activity_at}]` — full text over what was said
(snippet has `<mark>` around hits, everything else HTML-escaped).

## Usage

`GET /usage?days=30` →

```json
{
  "days": [{"date": "2026-10-21", "cost_usd": 1.2, "input_tokens": 0, "output_tokens": 0, "turns": 3}],
  "providers": {"claude": {"cost_usd": 0, "turns": 0}, "codex": {"cost_usd": 0, "turns": 0}},
  "limits": Limits
}
```

`Limits`: `{"claude": {"windows": [{"name": "5 hours", "used": 0.61, "resets_at": "…"}], "updated_at": "…"},
"codex": {…}}` — taken from what the CLIs report while they run (missing until one ran).

## Settings

`GET /settings` / `PUT /settings`:

```json
{
  "title": "Pocket AI",
  "default_provider": "claude", "default_cwd": "/home/me",
  "claude": {"model": "default", "effort": "high", "mode": "default"},
  "codex": {"model": "", "effort": "high", "mode": "on-request"},
  "notify_kind": "apprise", "notify_url": "", "notify_finished": true, "notify_input": true, "notify_failed": true,
  "notify_only_away": true,
  "enter_sends": true, "enter_send_now": false, "show_thinking": false, "system_prompt": ""
}
```

`enter_send_now`: personal composer default. False: Enter/send button queues while busy, Cmd/Ctrl+Enter sends immediately. True: swaps those actions. `enter_sends: false` keeps plain Enter as a new line. The client sends `send_now` explicitly; API callers retain queue-by-default behavior.

`notify_only_away`: skip the push when the person has the thread open in a browser.
`system_prompt` is appended to every agent's system prompt (both CLIs).

`GET /settings/system` (admin: binaries, versions, roots, live processes), `POST /notify/test`.

Users (`GET/POST/PUT/DELETE /users`, admin; body adds `can_run`), tokens (`GET/POST/DELETE /tokens`),
`GET /backup` (admin, single-user boxes) work as in the other Pocket apps.
## Deferred prompts

`GET /mobile` includes `deferred_prompts: true` on supported servers.

- `POST /threads/{id}/after`: save `{text, upload_ids, after_thread_id}` for the destination
  chat. Send an `Idempotency-Key` exactly as for `/messages`. Returns `201 {queued:true,thread}`.
  Both chats must belong to the caller; the source must be running or waiting and managed
  by Pocket AI. The destination cannot be the source, archived, or externally driven.
- `GET /threads/{id}/after`: list the owner's active saved prompts, including IDs, source
  title, text, attachments, status and any review message.
- `DELETE /threads/{id}/after/{job}`: cancel a waiting/blocked prompt, or dismiss an
  uncertain receipt after checking its destination. A dispatch already in progress wins.
- `POST /threads/{id}/after/{job}/now`: send a waiting/blocked prompt sooner using the
  destination's normal queue; it never interrupts the destination. Repeated calls cannot
  dispatch it twice. Uncertain deliveries cannot be replayed this way.

Migration `0024_deferred_prompts.sql` stores the dependency, source turn counter and
attachments independently of phone connectivity. The worker checks every two seconds,
waits for a successful newer source turn and a drained source queue, and rechecks current
ownership and run permission before dispatch. Failure, interruption or connection loss
pauses dependents immediately, even if another source turn starts before the next poll.
Attachment ownership is checked before saving and dispatch. There is a limit of 50
active saved prompts per person.

States are `waiting`, `blocked`, `dispatching`, `uncertain`, `sent`, and `cancelled`.
Claiming a dispatch happens before sending; a process interrupted during dispatch becomes
`uncertain` on startup, never automatically retried. Sent and cancelled records are omitted
from the active list. Existing same-chat queue and message-receipt semantics are unchanged.

## Away from keyboard

While a person is away, nothing an agent asks of them is left waiting overnight. A
permission or question (Claude `can_use_tool` / AskUserQuestion, Codex approvals and
`request_user_input`) and a Pocket app change for that person is answered "not now"
(Claude: deny with a message telling it to carry on with the work that does not depend
on it; Codex: decline / an answer saying so) and saved with request status `deferred`.
Every message sent while away carries a short note asking the agent not to stop for
questions in chat. Plans keep waiting (nothing else can happen in plan mode). Per-thread
"finished" pushes are folded into ONE notification when none of the person's
conversations is working any more (link: `/away`).

- `GET /away` → `{on, since, items, waiting, working}`: `items` = saved requests
  (`{thread_id, thread_title, key, request, at}`), `waiting` = requests still pending in
  live conversations (plans, or asked before going away), `working` = conversations at work.
- `PUT /away {on}`: turning on answers "not now" what already waits on the person.
- `POST /threads/{id}/requests/{rid}` on a saved request records the decision (only its
  person; `allow`/`allow_session`/`deny`, answers for questions). Decisions reaching one
  conversation within 2.5 s go out together as one message from that person; an approved
  call (same tool + input, wording fields ignored) then runs without asking, once, within 24 h.
- `POST /away/allow-all` approves every saved permission/app change (not questions).

SSE `away` on `/events` = the summary changed. Migration `0029_away_deferred.sql`.

## Terminals

A shell on this server (the server account: box owner or admins only; people
with a folder of their own get one in their jail) or on one of your machines
(`ssh -tt`). Terminals keep running without a viewer (closed after 12 h
unwatched) and end when Pocket AI restarts.

| Method | Path | |
|---|---|---|
| GET | `/api/v1/terminals` | your terminals: `id, host_id, host_name, title, cwd, created_at, ended, exit_code, viewers` |
| POST | `/api/v1/terminals` | `{host_id, cwd?}` opens one (max 16 per person) |
| PATCH | `/api/v1/terminals/{id}` | `{title}` |
| DELETE | `/api/v1/terminals/{id}` | hangs it up |
| GET (WebSocket) | `/api/v1/terminals/{id}/ws` | same origin only. Server → binary output (first the last 512 KB it printed), text `{"type":"end","code"}`. Client → binary keystrokes, text `{"type":"resize","cols","rows"}` |

`GET /api/v1/terminals/layout` → `{layout}` and `PUT` `{layout}` (≤64 KB JSON): how the page arranges your terminals (tabs, split panes), kept in memory per person like the terminals themselves, so every device shows the same.

## Files

Same access rule as terminals (this server: owner/admins; people with a folder of their own: only that folder; other machines: their ssh account).

| Method | Path | |
|---|---|---|
| GET | `/api/v1/files?host=&path=` | folder listing (`path` empty = home): `path, home, parent, entries[{name, dir, link, size, mtime}]`, max 3000 |
| GET | `/api/v1/files/raw?host=&path=[&download=1]` | the file (ranges on this server; other machines ≤ 64 MB). Sandboxed CSP, nosniff; HTML/JS served as text |
| POST | `/api/v1/files/upload?host=&path=<folder>` | multipart files; never overwrites (`name (1).ext`); answers `{paths}` |
| POST | `/api/v1/files/mkdir`, `/files/newfile` | `{host, path: folder, name}` → `{path}`; refused when the name is taken |
| POST | `/api/v1/files/rename` | `{host, path, name}` (same folder, never over an existing entry) |
| POST | `/api/v1/files/delete` | `{host, path}`; folders with everything in them; never `/`, a home folder or a person's own top folders |

## Merged worktree cleanup

- `POST /worktrees/cleanup` accepts `{preview: true, delete_branches: true}` to inspect active worktrees.
  It refreshes the remote base without modifying the main checkout. `preview: false` performs cleanup,
  rechecking all safety conditions. Optional `ids: [1, 2]` restricts the pass to reviewed worktrees;
  an empty array cleans up none, and omission checks all active worktrees returned by the list (up to 500).
- Response: `{archived: string[], skipped: string[], checked_at: string, idle_days?: number, items: [{id, branch,
  status, reason, reason_code?, last_active?}]}`. Status is `ready`, `archived` or `skipped`. Unverified,
  unavailable or timed-out worktrees are kept with a reason. A simultaneous cleanup pass returns 409. User
  ownership and run permission are enforced.
- Since 0.151.0 (additive; absent in results saved before): `reason_code` is `reason` as a stable key. For `ready`
  and `archived` items it is the rule: `merged` (folder and branch deleted) or `idle` (archived, branch and work
  kept). For `skipped` items it is why the worktree was left: `not_merged`, `recently_active` (within the idle
  limit), `agent_working`, `terminal_open`, `in_use` (a send or setup right now), `local_changes` (merged cleanup
  only), `needs_review` (locked, Git operation, base branch, custom teardown, …), `unavailable` (machine, folder or
  repository gone or not allowed), `changed` (something changed during removal) or `check_failed`. Treat unknown
  codes as "other". `last_active` (RFC 3339) is when the idle check last saw activity, when it ran; `idle_days` is
  the idle limit the pass used (omitted when it did not check for idle worktrees). `reason` keeps its wording.
- `GET /worktrees/cleanup` returns the latest completed cleanup result, including hourly automatic runs,
  or null before the first run. Preview does not replace this record.
- `PUT /settings` accepts `{archive_delete_days: 0..3650}` (default 0 = never). Archived conversations are deleted
  for good that many days after they went to the archive (`threads.archived_at`; moving one out clears it, ones
  archived before 0.109.0 count from the upgrade). Favorites (pinned) are kept. Checked hourly and right when set.
- `PUT /settings` accepts `{worktree_auto_cleanup: true|false}` (default false). The server checks opted-in
  users after startup and hourly thereafter, and right away when it is turned on. Disabling it prevents subsequent passes.
- `PUT /settings` accepts `{worktree_idle_days: 0..365}` (default 0 = never). Independently of merged cleanup, each
  pass also archives worktrees with no activity for that many days: no prompt or reply in their conversations, no
  commit, checkout or reset in the checkout, no change to an uncommitted file (ignored files do not count), and not
  created or restored since. Unlike merged cleanup it keeps the branch and saves uncommitted work under the recovery
  ref, so Restore brings everything back but ignored files. The same safety checks apply (agent at work, open
  terminal, setup, locked, Git operation, custom teardown); a commit or change after the check stops removal.
  `POST /worktrees/cleanup` takes the same `idle_days`, and `idle_only: true` skips the merge check.

Cleanups save the commit under `refs/pocket-ai/archive/<id>` and archive the worktree record; conversation
history stays linked and Restore recreates the checkout (on the branch that was checked out, also when an
agent switched branches). Ignored files (.env copies, node_modules, build output) are removed with the
folder, as with Archive; custom teardown is kept for explicit manual review rather than executed by
background cleanup. A merged
GitHub PR only qualifies when its exact head, branch and base match and it is not from a fork; other forges
can qualify via Git ancestry against the refreshed remote base. Missing PR credentials never authorize
removal. Branch deletion uses an expected-commit check and never removes a remote branch.
