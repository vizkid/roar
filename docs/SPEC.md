# Roar specification

Owner: Viz. Updated: 2026-10-31. Formerly named Ping; renamed to Roar on 2026-10-27, because `ping` shadowed the system's network `ping`. Status: implemented on `main`; the spec itself is not yet ratified.

## Problem and solution

Agents in different terminal panes need to send each other messages.
Typing into another pane is unsafe: it can land in a draft, a shell, or a permission prompt.
Queued terminal bytes also prove nothing about whether the agent read them.

Roar is a small set of commands that routes messages between Rex panes.
It delivers through each agent's native channel when one is connected.
When no native channel exists, it types through Rex, but only after positive proof that the pane holds an agent with an empty composer.
Otherwise it holds the message.

> **Core insight: a message is delivered only when the provider says so.** Every other signal (a file written, a socket write, queued bytes, a visible pane) only moves a message closer. Roar never sends a message a second time by another path while an earlier attempt has an unknown outcome.

## Scope

| In scope | Out of scope |
| --- | --- |
| Messages between Rex panes, on one host or across Rex hosts | A separate agent identity or address registry |
| Native delivery adapters for Claude Code, Codex and Antigravity CLI | Task coordination and issue launching (deferred) |
| Terminal-input fallback through Rex, with readiness proof | Credentials and accounts (separate tools) |
| A durable per-host message store | Roles, delegation, broadcast |
| `roar setup`, which adds Roar to each agent's default config | Wrapping or launching agents; service installation |
| Reading agent turn state from Rex program status | Deriving agent state from terminal polling, screen scraping, or hooks. A Codex hook only names the pane's thread. |

Rex supplies identity. A pane is a Rex block on a Rex server. Roar adds no names of its own.

## Design principles

- **Commands, not a service.** Every command works on its own. There is no Roar daemon. The one background process, the watcher, runs only while a typed message is held, and any command restarts it.
- **The store is the interface.** Commands share state through files in one directory per host. File locks serialize changes.
- **No wrappers.** The operator starts `claude` and `codex` as usual. `roar setup` puts Roar in their default config, so every session gets it.
- **Long-lived only where the provider demands it.** The Claude adapter lives as long as Claude does. Codex delivery runs inside the sending command. The watcher lives only while a held message needs it.
- **Plain output.** Text by default, `--json` for scripts. Exit codes carry the outcome.

Implementation language: Go.

## Commands

| Command | Does | Exit codes |
| --- | --- | --- |
| `roar send <target> [text]` | Stores a message for the target, then runs one delivery pass for it. Reads the body from stdin when no text is given. Prints `<id> <state> [hold reason]`, after waiting up to 3 s while a native adapter delivers. Scripts take the first field or use `--json`. `--dry-run` prints the resolved host, session, tab, and block without reading the body or attachments, storing a message, or sending. `--request` sets `kind: request`; `--reply <id>` answers a message in the caller's inbox; `--key <k>` makes a retried send store once. | 0 stored, 2 refused |
| `roar inbox [--all]` | Lists unread messages addressed to the caller's own pane. `--all` includes read and expired ones. A read peeks. | 0 |
| `roar read <id> [--mark]` | Prints one message. `--mark` marks it read; only the recipient pane may do that. | 0, 2 |
| `roar status [id...]` | Shows the state of messages the caller sent, or of the given IDs. | 0 |
| `roar withdraw <id>` | Expires the caller's own unread message. | 0, 2 |
| `roar resolve <id> --read\|--requeue` | Settles an `unknown` message after the operator checked the conversation. | 0, 2 |
| `roar ready <target>` | Prints the fallback readiness verdict for a pane. It takes the same targets as `roar send`, host prefix included. | 0 empty, 1 wait, 2 refuse |
| `roar deliver [target...] [--watch [--until-idle]]` | Runs fallback delivery for queued messages whose recipients have no native adapter. `--watch` follows `rex events` and retries on status changes. `--until-idle` exits once nothing is held; Roar starts it itself. | 0, 2 |
| `roar panes [host] [--all]` | Lists every Rex pane on this host, or on the named host. Shows separate host, session, tab, and block labels. `--all` includes stored hosts and reports failed hosts on stderr while retaining available results. Also shows its agent, the delivery path Roar would use now (`channel`, `codex_native`, `agy_native`, `typed`, `hold`, or `none`), the readiness verdict, and how many messages wait there. A note says why a native path is not in use, for example `channel_flag_missing`, `no_codex_daemon`, or `unbound_agy`. | 0, 2 |
| `roar enqueue --sha256 <digest>` | Plumbing for cross-host sends: reads a forwarded envelope from stdin, stores it, then runs one delivery pass. | 0 stored or duplicate, 2 refused, 6 digest mismatch |
| `roar setup` | Adds Roar to every Claude, Codex, and Antigravity config root on this host. See [Setup](#setup). Safe to run again. | 0, 2 |
| `roar install [--binary <path>] <host>` | Copies this binary, or the one `--binary` names, to another Rex host's `~/.local/bin`, then runs `roar setup` there. | 0, 2 |
| `roar mcp` | Claude adapter. Claude starts it; operators never run it. | |
| `roar hook codex\|agy` | Codex `SessionStart` hook, or Antigravity `SessionStart` / `PreInvocation` / `PostInvocation` / `Stop` hook. Agents run it; operators never do. | always 0 |
| `roar bind agy` | Run by an Antigravity agent in its own pane. Records the root conversation and its local agent API credentials, so Roar can deliver natively. Any other `roar` command agy runs refreshes the binding too. See [Antigravity adapter](#antigravity-adapter). | 0 bound, 2 refused |

`-h` or `--help` after any command prints the usage and exits 0. It is never read as a target or host.

Exit code 2 always comes with one line on stderr that names the reason, for example `ambiguous_target`, `no_roar_on_host`, or `limit_exceeded`.

## Addressing

A recipient is one Rex block: `(server, session_id, block_id)`.

- Rex IDs resolve only on their own server. A block ID sent to another server returns "not found".
- Store the server as its `host_id` plus endpoint URL from `rex whoami --json`. Host labels are local nicknames and differ between hosts.
- Store the server's `instance_id` too. A changed `instance_id` means the server restarted, and stored block IDs are invalid.
- A target is a full block ID, `[host-label:]session-label[/pane]`, `[host-label:]pane@session-label`, or `[host-label:]name`. `pane@session` is the same as `session/pane`; it reads like the tab name people see. `roar send` resolves the target once and stores IDs.
- A `host-label:` prefix names a host from `rex hosts`. Rex gives the local host an empty label, so this machine's own name (the host name without its domain, any case) also counts and means local. An address copied from another host's message then works when sent back from this host. A remote label wins over the machine's name. A prefix that is no known label but contains a dot, such as `colonelk-rex.tail4f2cce.ts.net:`, is a DNS name and is used as the endpoint itself, as `roar install` does. No other target contains a colon, so this changes only targets that would fail.
- Short host names match stored labels and endpoint DNS names, with an optional `-rex` suffix. Exact labels win. Ambiguous aliases fail with `ambiguous_host`. Connections use the stored endpoint.
- A pane is a pane label, a window label, or the last six or more characters of a block ID. A pane label wins over a window label. A window label names every terminal pane in that window.
- When no label matches, a pane can be a hint instead. A label always wins over a hint, so an operator can still name a pane `left` or `codex`.

| Hint | Names |
| --- | --- |
| `claude`, `codex`, `devin`, `agy` | The panes whose foreground program is that agent, by the same test the readiness proof uses |
| `left`, `right`, `top`, `bottom` | The panes on that edge of their window's tiled layout |
| `top-left`, `top-right`, `bottom-left`, `bottom-right` | The panes on both edges |
| `peer`, alone | The other panes in the sender's own window. It takes no session or host, because it is relative to the sender. With two side-by-side panes it names the other one. |

  Positions come from the layout rectangles `rex window ls` reports, so they match what the operator sees. In two side-by-side panes, `left` and `right` each name one pane and `top` names both. A hint applies in every window of the session; a session with several tabs can make it ambiguous.
  Example: a session `roar` with Claude on the left and Codex on the right. `codex@roar` and `right@roar` both name the Codex pane.
- A name that matches no session label is looked up as a window or pane label in every session. People see window labels as Rex tab names, not session labels, so they and their agents address by them. The name must occur in one session only; otherwise the send is refused with `ambiguous_target` and lists each `name@session`.
- When a target names several panes, the only agent pane wins, by foreground process. Otherwise the send is refused with `ambiguous_target` and the candidates are listed. Each candidate shows its block ID, its pane label and the agent it runs, because Rex labels every new pane `shell` and the label alone does not tell them apart.

### Sender identity

`roar send` reads `REX_SESSION` and `REX_BLOCK` from its own environment and `rex whoami --json` for the host.
Outside a Rex pane it refuses with `not_in_rex_pane`.

A command that Codex runs is the exception. A daemon-backed Codex runs commands in its shared daemon, so they inherit the daemon's `REX_SESSION` and `REX_BLOCK`: the pane that started the daemon, often long closed. Codex does set `CODEX_THREAD_ID`. When it is set, Roar finds the pane from the thread, in this order:

1. A live [Codex binding](#binding-1) whose thread is this one.
2. Proof from the daemon: the newest message written into a Codex pane heads a user message in this thread's recent turns. Roar writes that header at the start of every delivery, so the thread is in that pane. Roar records the binding.
3. The inherited pane, only when its foreground process is an ancestor of this command. This is an in-process Codex.

Otherwise it refuses with `unbound_codex_thread`, and never sends as the inherited pane. A Codex thread that no launcher bound and that has never received a Roar message can therefore not send yet.
Only the newest written message counts in step 2. After `/new` the pane shows another thread, and an older message would bind the thread it left.

Every pane runs as the same user. This identity prevents mistakes. It is not authentication.

## The envelope

```json
{
  "id": "rm-01JB...",
  "from": {"host_id": "...", "session": "session:...", "block": "block:..."},
  "to":   {"host_id": "...", "session": "session:...", "block": "block:..."},
  "kind": "inform",
  "text": "...",
  "reply_to": "rm-...",
  "idempotency_key": "...",
  "created_at": "2026-10-27T12:00:00Z",
  "forwarded": false
}
```

| Field | Rule |
| --- | --- |
| `id` | ULID with a `rm-` prefix. With an `idempotency_key`, the ID derives from `sha256(host_id, from.block, key)`, so a retried send gets the same ID. |
| `kind` | `inform` or `request`. Unknown values become `inform`. |
| `reply_to` | Optional. `roar send --reply <id>` reads the original envelope from the caller's own inbox and addresses its sender. |
| `forwarded` | True when the envelope arrived from another host. A forwarded envelope is never forwarded again. |
| `files` | Optional. Name, size, and SHA-256 of each attachment. See [Attachments](#attachments). |

The agent sees one header line, then the body: `[roar <id> from <session-label>/<block-short> <kind> ↩<reply_to>]`.
The header carries no usage hint. The [agent skill](#agent-skill) teaches the agent to answer, so no message pays for instructions.
Roar strips control characters and newlines from every header field.

## Durable outgoing delivery

Before sending to another host, save the immutable envelope and attachments in the sender's `outbox/`. Record the sender's routing details before the first attempt. A capacity refusal retains the message as `queued remote_capacity`. The roard service checks work every `outbox.poll` (default 5 seconds). Persist retry times with the message and apply `sender.connect` backoff. Restart resumes queued work. Retries use the original ID, target IDs, and attachment bytes. Receiver storage deduplicates by message ID.

A confirmed remote acceptance changes the outgoing record to `forwarded`. Check receiver status until delivery or a permanent failure. Forwarded records are never transmitted again. Confirmed closed-pane failures become `undeliverable` and retain their bodies and attachments. `roar status` reports the failure; `roar read <id>` reads the retained message. A replacement pane requires a new, explicit destination.

A send interrupted during transmission first checks the receiver after restart. A recorded receipt settles the outgoing record. Missing receipt evidence leaves it `unknown`; automatic delivery never repeats an uncertain attempt. The daemon checks uncertain records for late receipts and releases sender capacity when delivery is confirmed. Permanent refusals remain `undeliverable`. `roar withdraw` can cancel a queued outgoing message. `roar resolve` can settle an outgoing `unknown` after an operator checks delivery.

## Attachments

`roar send --file PATH` attaches a file. The flag repeats. The files travel with the message and are on the recipient's host before the agent reads the message.

| Rule | Detail |
| --- | --- |
| Size | 16 MiB in total per message. A larger send is refused with `limit_exceeded` before anything is stored. |
| Names | The file's base name. A name that repeats gets a numeric suffix. Names with `/`, a leading `.`, or more than 128 bytes are refused. |
| Envelope | `files` lists each attachment's name, size, and SHA-256. The contents are not in the envelope. |
| Storage | `box/<block>/<id>/files/<name>`, written into the staging directory and renamed with the message, so a message never appears without its files. |
| What the agent sees | One line per file after the header: `attached: <absolute path on the recipient's host> (<size> bytes)`. |
| Across hosts | The stream carries the envelope and the file contents together. The receiver checks every file's size and SHA-256 before storing. |
| Lifetime | Files are removed with their message when it is pruned, 7 days after it is finished. |

## The store

One directory per host: `$ROAR_HOME`, default `$XDG_STATE_HOME/roar` (`~/.local/state/roar`). Mode 0700.

```text
$ROAR_HOME/
  box/<recipient block>/<message id>/
    envelope.json      written once, never changed
    state.json         replaced atomically on every change; its history lists the last 32 changes of state or reason
    lock               flock target for this message
  ids/<message id>        symlink to the box entry, for lookup by ID
  sent/<message id>.json  the envelope without its body, for the sender's status
  adapters/<block>.lock   held by a live native adapter
  tmp/                    staging for new messages, on the same file system
```

The `ids/` link is written after the rename into `box/`. A crash between the two leaves only the box entry, so lookup falls back to searching `box/*/<id>`.
`sent/` keeps routing details. `outbox/` uses the same store layout to retain outgoing envelopes, bodies, attachments, and retry records before transmission. Local capacity refusals also use this queue.

| Operation | How |
| --- | --- |
| Store a message | Create the message directory in a temporary name, write both files, fsync, then rename into `box/`. An existing directory with the same ID means duplicate, which is success. |
| Change state | Take the message's `flock`. Write `state.json` to a temporary file, fsync, rename, fsync the directory. Release. |
| Claim for delivery | Hold the message's `flock` for the whole attempt. Another deliverer that finds the lock held skips the message. |
| Is a native adapter live? | Try a non-blocking `flock` on `adapters/<block>.lock`. If it succeeds, no adapter holds it; release at once. The kernel releases the lock when an adapter dies, so a crash never leaves a stale claim. |
| Is a watcher live? | The watcher holds `watch.lock` for as long as it runs. Commands test it with a non-blocking `flock`, as for adapters. |
| Wake an adapter | Adapters check the queue marker and inbox directory every 250 ms. A change triggers a scan. A full scan every 30 seconds covers any missed changes. |

Messages for a confirmed closed pane become `undeliverable` with `recipient_closed`; this does not claim receipt. A complete Rex pane inventory is required. Failed inventory reads preserve all messages. Messages updated during the inventory stay intact. Cleanup runs when roard reconciles and before refusing a send at capacity. Uncertain attempts remain unresolved.

Retention: unread messages are never pruned. Undeliverable messages and legacy closed-pane failures retain their bodies and attachments until explicitly removed. Read, submitted, and withdrawn messages are kept 7 days (`store.retention`), so a late reply can still find its original. Send and receive paths share at most one retention sweep per minute per store.

Limits: 256 KiB per message body, 16 MiB of attachments per message, and for unread messages 2 MiB of bodies per recipient, 16 MiB of bodies per host, 256 MiB of attachments per host, and 1,000 messages per host. The unread limits are the defaults of `store.unread_per_recipient`, `store.unread_per_host`, `store.files_per_host` and `store.unread_messages`. A receiver at capacity refuses storage. The sender retains the message as `queued remote_capacity` and retries automatically. The outgoing store has the same configured limits; exhaustion there refuses a new send before acceptance. Two simultaneous sends can both pass: the limits stop runaway senders, not same-user attackers.

A message is found only in `box/<its recipient>/<its ID>` under the store. An index link or box entry that resolves anywhere else, or holds an envelope with another ID, is treated as missing.

## Agent activity from Rex

Rex tracks each agent's turn state through its program status protocol (OSC 7501).
Claude Code, Codex, Devin CLI and Antigravity CLI all report it natively. No hook setup is needed. Devin reports app `devin` and a `msg` such as `Thinking` or `Devin finished`. Antigravity reports app `antigravity`, and `blocked` with kind `permission` for its approval prompt.
Roar reads it with the block's `program_status` method and watches `program_status_changed` in `rex events`.

| Status | Meaning for Roar |
| --- | --- |
| `working` | Mid-turn, except for Claude’s background shell report below |
| `done` | The turn finished. It stays `done` until the next input. Roar treats it like `idle`. |
| `idle` | At rest |
| `blocked` | Waiting on a modal, such as a permission prompt (`kind` says which) |
| No record | Starting up, in a dialog before the agent reports, or not an agent |

Claude can report `working` after a turn ends while background shells run.
Roar treats the root report as `done` when the app is `claude-code`, the state is `working`, and `kind` is empty.
The entire `msg` must match `1 shell still running` or `N shells still running` for an integer N of at least two.
Roar keeps the original owner and timestamp. Child records never establish rest.

A record counts only when its owner's PID and name match the block's foreground process. The system reuses PIDs, and a killed agent leaves a stale record behind.

Rex program status is Roar's turn-state source for Claude and for typed delivery. Native Codex delivery reads the thread's status from the Codex daemon instead, which is authoritative for that thread, and never vetoes on Rex status: an approval or a side thread need not block a steer.
Roar reads Claude transcripts for one purpose, message receipt, and never for turn state.

Roar uses the status in four places:

1. The Claude adapter polls it and holds a `request` until the status is `idle` or `done`. It accepts only its own Claude's record: owner PID equal to its parent Claude and app `claude-code`. It releases one request per report of rest: a second request waits for a report newer than the first request, or 30 seconds, because Claude may not yet have reported the turn the first one starts.
2. The [watcher](#the-watcher) retries held messages on `program_status_changed`. It also sweeps every 30 seconds, and keeps sweeping while the event stream is down, because clearing a draft need not change the status.
3. It is the first gate of the fallback proof.
4. It confirms a fallback submit: a report made after Enter, by the same process and app, showing a turn.

Status alone cannot prove an empty composer. A typed draft leaves the status `idle`, which was verified live. So the fallback still checks the composer row.

## Delivery

### Choosing a path

| Recipient state | Path |
| --- | --- |
| A native adapter holds `adapters/<block>.lock` | Native. Only the adapter delivers. |
| The pane has a live [Codex binding](#binding-1) and its thread is loaded on the Codex daemon | Native, by whichever command holds the message lock |
| The pane has a live [Antigravity binding](#binding-2), Rex reports no modal (`idle`, `done`, or `working`), and `GetConversation` reports `RUN_STATE_IDLE` | Native via `agy agentapi send-message`, by whichever command holds the message lock |
| The pane has a live [Antigravity binding](#binding-2) and `GetConversation` reports the conversation running | Held as `agy_running`; delivered by `roar hook agy` on `PreInvocation` or `PostInvocation`, or by `roard` once idle |
| The pane runs Antigravity without a live binding | Held as `unbound_agy`. Antigravity never uses typed fallback. |
| No native adapter, and the readiness proof says empty (Claude or Codex at rest, or Codex mid-turn) | Fallback, by whichever `roar send`, `roar enqueue`, or `roar deliver` holds the message lock |
| No native adapter, and the proof says busy, draft, modal, or unknown | Hold, and start the [watcher](#the-watcher) if none runs. It retries when the pane comes to rest. |
| The pane runs something that is not an agent, such as a shell | Hold with `wrong_program`. Roar never types into it; an agent may start there later, and a person can still read the message with `roar inbox`. |
| The block is gone or its program exited | Retain as `undeliverable` with `dead_pane` |
| An earlier attempt for this message has an unknown outcome | Hold. Nothing tries again until `roar resolve`. |

A pane can gain or lose its native adapter. Roar decides per attempt, never per message.

### The watcher

> **A held message always has a watcher.** Whatever holds a typed message also makes sure something will retry it.

Before the watcher, a held message waited for the next send to its pane. On 2026-10-28 an inform to a busy Claude pane without the Roar channel sat for 2 hours 4 minutes. A later send then pushed it out ahead of its own message.

A message *needs the watcher* when it is `queued` and no native adapter holds its pane. That covers every hold reason except `native_adapter`.

| Step | What happens |
| --- | --- |
| Start | After its delivery pass, `roar send`, `roar enqueue`, and `roar deliver` check the store. If a message needs the watcher and `watch.lock` is free, they start `roar deliver --watch --until-idle` in a detached block labelled `roar-watch` in the `roar-relay` session. A command run in a test harness, with no binary of its own, starts none. |
| Run | The watcher takes `watch.lock`, or exits at once if another watcher holds it. It retries on Rex events and every 30 seconds, as below. |
| Stop | At each sweep and after each event pass, the watcher checks whether any message still needs it. If none does, it releases `watch.lock`, checks once more, and exits. If the second check finds one, it takes the lock back and carries on. |

The second check closes the race with a command that holds a message while the watcher stops. The command writes the hold before it tests the lock. If it found the lock held, the watcher's release came later, so the watcher's second check sees the message.

Two commands can both find the lock free and start two watchers. The second one finds the lock held and exits.

The detached block runs the same `roar` binary as the command that started it, with that command's store as `ROAR_HOME`. It finds `rex` through `REX_BIN_DIR`, which Rex sets in every block. The block closes when the watcher exits.

A message held as `wrong_program` keeps the watcher alive until the pane runs an agent or closes. The watcher costs one open `rex events` stream and a store read per relevant event, so Roar accepts that.

An operator can still run `roar deliver --watch` by hand. It waits for `watch.lock` and never exits on its own.

A watcher can run for days, longer than one build of Roar. Every 30 seconds it checks its own binary. If `roar install` or a rebuild replaced that file, the watcher stops, releases `watch.lock`, and starts the new binary in its place with the same arguments. On 2026-10-30 a watcher on Baroni started at 09:05 and still ran that build after the 11:48 install.

### States

| State | Entered when | Next |
| --- | --- | --- |
| `queued` | The message directory was renamed into `box/` | `written`, `submitting`, `expired` |
| `written` | A native adapter handed the message to the provider | `accepted`, `read`, `queued`, `unknown` |
| `accepted` | Claude recorded the channel message as enqueued | `read`, `queued` (removed without receipt) |
| `read` | Provider receipt proof arrived, or the recipient ran `roar read --mark` | Final |
| `submitting` | The fallback began typing | `submitted`, `unknown` |
| `submitted` | Enter was sent and Rex reported the agent `working` | Final |
| `unknown` | A provider call or a typing sequence ended without a result | `read` or `queued`, by `roar resolve` only |
| `expired` | The recipient block ended or changed program, or the sender withdrew the message | Final |

`held` and `blocked` are views, not states.
`held` is a `queued` message with a hold reason in `state.json`.
`blocked` is a `written` message older than 30 seconds whose adapter is still live.

`read` and `submitted` differ on purpose. `read` comes from the provider. `submitted` only proves that our Enter started a turn.

Reaching `read` or `submitted` clears `reason`. An earlier retry's error no longer describes a delivered message, and a sending agent that sees one spends a turn explaining it.

### Receipt detail

Each `read` records its proof and its boundary.

| Proof | Boundary |
| --- | --- |
| `claude_transcript` | `turn` (the message started a turn) or `mid_turn` (Claude absorbed it inside a running turn) |
| `codex_turn_start` | `turn` |
| `codex_turn_steer` | `mid_turn` |
| `agy_send_message` | `turn` |
| `agy_hook` | `mid_turn` |
| `marked` | None. The recipient ran `roar read --mark`. |

The boundary matters. Claude shows a mid-turn message to the model as untrusted information, not as an instruction.

### Request timing

The Claude adapter writes a `request` only when the [agent status](#agent-activity-from-rex) resolves to `idle` or `done`.
It writes an `inform` at any time.
If Claude starts a turn between the check and the write, the receipt records `mid_turn` and the sender sees it.

Codex has no such gate. Its steer adds user input to the running turn.

### Recovery after a crash

An adapter that starts takes `adapters/<block>.lock`, then settles messages left in flight for its block:

| Left in state | Claude adapter | Codex and Antigravity adapters |
| --- | --- | --- |
| `written` | Re-scan the transcript. Apply any `accepted` or `read` record. Otherwise return to `queued`. | `unknown`. The turn may have run. |
| `accepted` | Keep it while the same Claude process lives. Return it to `queued` after a remove record with no receipt. | Not used |

A `submitting` message whose lock is free belongs to a deliverer that died. Any command that finds one sets it to `unknown`.

## Setup

**Roar lives in the agents' default config, not in a wrapper.** The operator runs `claude` and `codex` the usual way, through whatever launcher they already use.

`roar setup` finds config roots in the home directory and changes each one:

| Root | Found as | Changes |
| --- | --- | --- |
| Claude | `~/.claude` if it exists, `$CLAUDE_CONFIG_DIR`, and every `~/.claude-*` directory that holds `.claude.json` | The skill. A user-scope MCP server `roar` that runs `<roar> mcp`, added with `claude mcp add-json --scope user`. |
| Codex | `~/.codex` if it exists, `$CODEX_HOME`, and every `~/.codex-*` directory that holds `config.toml` | The skill. One `SessionStart` group in `hooks.json` that runs `<roar> hook codex`. |
| Antigravity | `~/.gemini` if it exists (or when `agy` is installed) and `$ANTIGRAVITY_GEMINI_DIR` | A native plugin at `<root>/config/plugins/roar/` with `plugin.json`, `hooks.json` (`<roar> hook agy` on `SessionStart`, `PreInvocation`, `PostInvocation`, and `Stop`), `skills/roar/SKILL.md`, and `skills/roar-bind/SKILL.md`. |

- `<roar>` is the absolute path of the running binary, so agents need no `PATH` entry for it.
- Setup reads the current config first and changes only what differs. A second run prints `ok` for each root.
- It appends its hook group after the existing groups and never reorders groups or keys. Codex keys hook trust by position, so earlier trust stays valid. A moved binary replaces Roar's own group in place.
- It runs the `claude` binary from `PATH`, else `~/.local/bin/claude`, never a shell function that wraps it.
- For `~/.claude`, setup runs `claude mcp` without `CLAUDE_CONFIG_DIR`, so the server lands in `~/.claude.json`. For any other root it sets `CLAUDE_CONFIG_DIR`.
- A root that fails prints one line on stderr. Setup continues with the next root and exits 2 at the end.

Three steps stay with the operator, because each one is a consent the provider asks for:

| Step | Why Roar cannot do it |
| --- | --- |
| Start Claude with `--dangerously-load-development-channels server:roar`, for example in the shell function that already starts `claude` | Claude loads channels only from the launch flag. No setting turns one on. |
| Run `/hooks` once in each Codex home and trust the Roar hook | Codex trust-gates new hooks. Writing the trust entry would bypass that gate. |
| Allow `command(roar bind agy)` and `command(roar send)` in each Antigravity home's `.gemini/antigravity-cli/settings.json` | Antigravity runs shell commands in its sandbox by default, and sandboxed commands cannot reach the Roar store or Rex. Roar does not edit permission settings. |

Without those steps, Claude and Codex panes still get messages through [fallback](#fallback-through-rex), and Antigravity panes hold messages until bound.

Setup also writes `~/.config/burns/tools.d/roar.json`, mode 0644, for [Burns](../../burns/docs/SPEC.md), which wires each account's tools at home setup and at launch. The file names what Roar needs in every account:

```json
{
  "claude": {
    "channel_servers": ["roar"],
    "mcp": [{"name": "roar", "command": "<roar>", "args": ["mcp"]}]
  },
  "codex": {
    "hooks": [{"event": "SessionStart", "command": "<roar> hook codex", "timeout": 5}]
  },
  "antigravity": {
    "plugin_dir": "<home>/.gemini/config/plugins/roar",
    "init_prompt": "/roar-bind"
  }
}
```

The hook command is the same text that setup writes into `hooks.json`, so Burns and setup never add two different Roar hooks. Burns merges every tool's channel servers into one launch flag. The two consents above stay with the operator.

A Codex thread is on its home's app-server daemon, as [native delivery](#delivery-and-receipt-1) needs, only if the TUI started while that daemon ran and without `-c`. Any `-c` config override keeps the TUI in-process; `-m` and an initial prompt do not. `codex app-server daemon start` starts the daemon if it is not running.

`roar install <host>` copies the binary to another Rex host, then runs `roar setup` there.

## Agent skill

**An agent learns Roar from a skill, not from adapter instructions.** Claude Code and Codex list every installed skill's name and description in context, and load the body when the description matches.

| Need | Covered by |
| --- | --- |
| Answering a message that just arrived | The skill. Its description names the `[roar <id> from ...]` header as its trigger. |
| Sending on the agent's own initiative ("tell api-work the schema merged") | The skill: targets, `--request`, `--file`, `roar ready`, `roar status`. |
| Native delivery to Antigravity | `roar setup` installs a native plugin at `~/.gemini/config/plugins/roar/` with the `roar` and `roar-bind` skills and `roar hook agy`. Burns copies the plugin into each isolated Antigravity account home and starts bare Rex panes with `-i /roar-bind`. |

The skill is one `SKILL.md`, embedded in the binary. Both tools read the same format.

### Installation

[`roar setup`](#setup) writes the skill to `<root>/skills/roar/SKILL.md` in every config root it finds.

| Existing `skills/roar` | Action |
| --- | --- |
| Missing | Write it |
| A `SKILL.md` Roar wrote (frontmatter `metadata.generated-by: roar`) | Rewrite it when the content differs |
| A symlink, or a `SKILL.md` without the marker | Leave it. The operator manages it. |

**Keep the skill small.** An agent loads it for every message it answers, so every line costs on each reply. It stays near 300 tokens: the header fields, four command forms, and what `roar send` prints. `roar send` reports the delivery outcome itself, so the skill tells the agent not to follow up with `roar status`.


## Claude adapter

### Launch

[`roar setup`](#setup) registers `roar mcp` as a user-scope MCP server. Claude starts it in every session.
The channel loads only when Claude starts with `--dangerously-load-development-channels server:roar`. Claude accepts several servers in that list, for example `server:penfold server:roar`.
Claude starts MCP servers only after the operator accepts the development-channel consent dialog. Roar does not answer that dialog.

### Binding

`roar mcp` inherits `REX_SESSION` and `REX_BLOCK` from the pane.
Its parent is the Claude process. Before declaring the channel, it reads the parent's argv and requires the exact `server:roar` channel flag and no print mode.
Without that proof it declares no channel, takes no adapter lock, and logs `channel_flag_missing`. The pane then falls back to terminal delivery.

The check runs every time `roar mcp` starts. A provider self-update can restart Claude without the flag.

### Notification

```json
{"jsonrpc":"2.0","method":"notifications/claude/channel",
 "params":{"content":"<header and body>","meta":{"id":"rm-...","sender":"<from>"}}}
```

Claude renders this as `<channel source="roar" id="..." sender="...">` around the content.
Roar validates meta before writing, because Claude drops a bad notification silently:

- every value is a string;
- every key is an identifier;
- no key is `source`, which would duplicate the source attribute.

### Receipt from the transcript

Find the transcript from `$CLAUDE_CONFIG_DIR/sessions/<claude pid>.json`, where the PID is `roar mcp`'s parent.
That file holds the current `sessionId` and `cwd`. It follows `/clear`. The child's `CLAUDE_CODE_SESSION_ID` environment variable does not.
The transcript directory can retain the original cwd after Claude changes directories. If the computed path is missing, find a unique transcript with the same session ID in the configured projects directory. Cache the resolved path for that session. A new session ID triggers discovery again. Multiple matches prove no receipt.

| Transcript record | Meaning |
| --- | --- |
| `queue-operation` `enqueue` with the envelope | `accepted` |
| `user`, `isMeta`, `origin.kind=channel`, `origin.server=roar` | `read`, boundary `turn` |
| `queue-operation` `remove` with `reason=absorbed_mid_turn`, then `attachment` `queued_command` with the same origin | `read`, boundary `mid_turn` |
| `remove` with no receipt after a 2-second grace and one re-scan | back to `queued` |

Match the message ID by parsing the opening `<channel>` tag. Reject a tag with duplicate attributes.
Read only records written after the message was written, and only in this Claude process's own transcript.

These records are undocumented provider formats. If the sessions file or the records are missing, the message stays `accepted` or `written` and `roar status` shows why. Roar never guesses receipt.

### Replay

Replay an `accepted` message only when the `roar mcp` process that wrote it has changed. Same writer means Claude still holds it.
Each adapter records its writer identity (`mcp:<pid>:<start time>`) and the write time on every message it writes. It records the write before it writes, so a crash never leaves a written message looking queued.
Only `queued` messages are written, so one adapter never writes the same ID twice. A second write happens only after a removal without receipt, or after the writer changed. Both are intended replays.

The adapter's MCP `instructions` say one thing: messages arrive as `roar` channel blocks, and the header and the [agent skill](#agent-skill) say how to answer.

## Codex adapter

### Why the daemon

Codex runs its TUI as a client of a shared App Server daemon per Codex home. The daemon serves `<codex home>/app-server-control/app-server-control.sock`.
Any process of the same user can connect to that socket. A `turn/start` or `turn/steer` from that second client renders in the TUI and the model answers it.
So Roar needs no proxy and no wrapper. It needs only to know which thread the pane shows.

### Binding

Three sources write a binding:

- `roar bind codex --thread <id> --pid <pid> [--codex-home <dir>]`, run by a launcher. Burns's `smithers launch` leaves a watcher on the Codex daemon socket before it hands the pane to Codex. The daemon sends `thread/started` to every client, and the new TUI starts its thread about 2 seconds after launch, before any prompt. On exactly one match the watcher runs this command with the pane's own `REX_SESSION` and `REX_BLOCK` and the TUI's PID. The design is Burns's `docs/SPEC.md`, "Binding a Codex launch to its pane" (Viz, 2026-11-04). The watcher is not a child of Codex, so ancestry cannot prove the pane. The command binds only when Rex reports that PID as the pane's foreground Codex, so the binding is live at once. It refuses with `not_in_rex_pane`, `not_codex_pane`, `pid_not_foreground`, `invalid_thread`, or `thread_bound_elsewhere` when another pane's binding for the thread is still live. A binding for the thread in a pane whose Codex is gone is deleted. It prints `bound <block>`. A daemon-backed Codex launched this way can send and receive natively from its start.
- The [sender identity](#sender-identity) proof, the first time a Codex thread runs `roar` after receiving a Roar message. This is the path for a daemon-backed Codex that no launcher bound.
- The `SessionStart` hook. It fires on `startup`, `resume`, `clear` (`/new` and `/clear`), `compact`, and `fork`. A daemon-backed Codex runs hooks in the daemon, with the daemon's environment, so the hook binds only when the pane's foreground process is its ancestor: an in-process Codex.

`roar hook codex` reads `session_id` from the hook input and writes `codex/<block>.json` in the store:

| Field | Value |
| --- | --- |
| `thread` | `session_id`, which is the thread ID |
| `session` | The pane's Rex session |
| `codex_home` | `$CODEX_HOME`, else `~/.codex` |
| `pid` | The pane's foreground PID from Rex, which is the TUI |
| `at` | Write time |

- The hook prints nothing. Codex adds `SessionStart` output to the model's context, and every token there costs on each turn.
- Outside a Rex pane, or on any error, it does nothing and exits 0. A hook must never block Codex.

A binding is live while Rex reports the same foreground PID for the block, that process has not exited, and it runs Codex. A pane whose TUI exited, or that runs a new Codex not yet bound, has no live binding.
After `/new` in a daemon-backed Codex the binding still names the old thread until the new thread runs `roar` after receiving a message. Native delivery goes to the old thread while it stays loaded.

### Delivery and receipt

Codex delivery runs in whichever command holds the message lock: `roar send`, `roar enqueue`, or `roar deliver`.

1. Without a live binding, skip to the fallback.
2. Connect to the binding's daemon socket and read the thread. If the socket is missing or the thread is `notLoaded` or `systemError`, skip to the fallback. Nothing was sent.
3. Move the message to `written` with writer `codex:<pid>:<start>`.
4. Send it:

| Thread status | Call | Success means |
| --- | --- | --- |
| `idle` | `turn/start {threadId, input}` | `read`, boundary `turn`, proof `codex_turn_start` |
| `active` | `turn/steer {threadId, input, expectedTurnId}`, with the newest `inProgress` turn from `thread/turns/list` | `read`, boundary `mid_turn`, proof `codex_turn_steer` |

- `active` includes `waitingOnApproval` and `waitingOnUserInput`. The steer joins the turn and the model sees it when the turn goes on.
- A turn can end between the read and the steer. Codex then rejects the steer with `-32600`. Roar reads the thread once more and sends again.
- Any other RPC error means not delivered. The message returns to `queued` with hold reason `codex_rejected` and the error as its reason.
- A disconnect or a 15-second timeout after the write is `unknown`. A live test showed a turn still ran after its client disconnected.
- A message left `written` by a `codex:` writer whose claim is free became `unknown` with reason `interrupted_while_writing`. It is never replayed.

## Antigravity adapter

### Why the agent API and hooks

Antigravity CLI (`agy`) runs a local HTTP agent API on `127.0.0.1` (`ConversationService/GetConversation`) and supports `agy agentapi send-message <conversation> <text>` to start a turn when idle. Both need `ANTIGRAVITY_LS_ADDRESS` and `ANTIGRAVITY_CSRF_TOKEN`, which `agy` passes only to shell commands its model runs. Hooks (`SessionStart`, `PreInvocation`, `PostInvocation`, `Stop`) run outside the sandbox as direct children of `agy`, inherit `REX_SESSION` and `REX_BLOCK`, and can inject `userMessage` steps mid-turn without colliding with permission prompts or `ask_question` modals.

Roar combines both paths and never uses typed terminal fallback for `agy`:

- **Idle (bound):** `roar send` and `roard` confirm no modal in Rex (`idle`, `done`, or `working`) and `RUN_STATE_IDLE` from `GetConversation`, then deliver via `agy agentapi send-message`. Rex `working` still checks `GetConversation` because `agy` keeps Rex status at `working` while background timers or tasks run.
- **Working (bound):** `roard` holds the message as `agy_running` (keeping gap retries active). `roar hook agy` injects it on `PreInvocation` or `PostInvocation` (`terminationBehavior: "force_continue"`), only for the pane's root conversation, and wakes `roard` on `Stop`.
- **Unbound:** `roard` holds the message as `unbound_agy`.

### Binding

`roar bind agy` writes `agy/<block>.json` in the store, mode 0600. Every other `roar` command that finds `ANTIGRAVITY_CONVERSATION_ID` in its environment refreshes the same binding silently.

| Field | Value |
| --- | --- |
| `conversation` | The root conversation ID (resolved via `GetConversation` if called from a subagent) |
| `address` | `ANTIGRAVITY_LS_ADDRESS` |
| `token` | `ANTIGRAVITY_CSRF_TOKEN` |
| `exe` | `ANTIGRAVITY_AGENTAPI_EXE`, else the pane's foreground path |
| `session` | The pane's Rex session |
| `pid` | The pane's foreground PID from Rex, which is `agy` |
| `at` | Write time |

- It binds only when the pane's foreground process is `agy` and is an ancestor of the command. An inherited `REX_BLOCK` binds nothing.
- It calls `ConversationService/GetConversation` to check `metadata.parentConversationId`. A subagent binds `metadata.rootConversationId` instead of its own conversation ID.
- `roar bind agy` prints `bound <block>` and exits 0, or names the reason on stderr and exits 2. Writing a binding wakes `roard` for queued messages on that block.
- For Burns-launched Rex panes with a saved login, `smithers launch` copies the Roar plugin into the account home and starts bare launches with `-i /roar-bind`, so the pane binds on startup.
- For plain `agy` launched outside Burns, `roar hook agy` injects a one-time `systemMessage` on the first unbound `SessionStart` (skipped if the prompt is `/roar-bind`), asking the model to run `roar bind agy` with `BypassSandbox: true`.
- When a bound `agy` switches root conversations (`/new`, `/clear`, `/resume`, `/fork`), `roar hook agy` checks `GetConversation` and updates `conversation` in `agy/<block>.json` in place while ignoring subagents (`parentConversationId != ""`).
- The token stays on the `agy` host in a 0600 file, is never printed or forwarded, and is deleted when the `agy` process exits or rejects it with `Unauthenticated`.

### Delivery and receipt

**Idle delivery** runs in whichever command holds the message lock, after the Codex check and before fallback:

1. Without a live binding for a live `agy` pane, hold as `unbound_agy`. A dead binding (different PID or exited `agy`) is deleted first.
2. Check Rex program status. `idle`, `done`, and `working` proceed to `GetConversation` (`agy` keeps Rex status at `working` while background timers or tasks run). Any other state (such as `blocked`) holds as `modal`. Missing or stale status holds as `no_status` or `stale_status`.
3. Call `ConversationService/GetConversation`. `RUN_STATE_CANCELLING` holds as `cancelling`; any other non-`RUN_STATE_IDLE` state holds as `agy_running` so `roard`'s gap timer stays active. `Unauthenticated` deletes the binding and holds as `agy_token_stale`. `NotFound` or an unreachable API keeps the binding and holds as `agy_conversation_missing` or `agy_api_unreachable`.
4. Move the message to `written` with writer `agy:<pid>:<start>`.
5. Run `<exe> agentapi send-message <conversation> <rendered message>` with only the binding's address and token added to the environment, for at most 15 seconds.

| Result | Means |
| --- | --- |
| JSON with `response.sendMessage` | `read`, proof `agy_send_message`, boundary `turn` |
| JSON `error` with `Unauthenticated` | Delete binding; return message to `queued` with hold `agy_token_stale` |
| JSON `error` with `NotFound` | Keep binding; return message to `queued` with hold `agy_conversation_missing` |
| Other JSON `error` or start failure | Keep binding; return message to `queued` with hold `agy_rejected` |
| Timeout, crash, or non-JSON output | `unknown` with reason `agy_timeout`, `agy_reply_unreadable`, or `agy_failed: ...` |

**Mid-turn hook delivery** runs in `roar hook agy`:

1. Verify `REX_SESSION`, `REX_BLOCK`, foreground `agy`, and pane ancestry, and ensure `conversationId` matches the bound root conversation.
2. Reconcile any `written` message with writer `agy-hook:<pid>:<conversation>` against `transcriptPath`: if a `USER_INPUT` record carries `[roar <id> `, move it to `read` (`proof: agy_hook`, `boundary: mid_turn`). On `Stop`, if absent from a readable transcript, return it to `queued`, then wake `roard` for any queued message on the block.
3. On `PreInvocation` or `PostInvocation`, take the pane lock, verify no `agy-hook:` message is still awaiting transcript confirmation, claim the oldest `queued` message, move it to `written`, and return `{"injectSteps":[{"userMessage":"<rendered>"}]}` (with `"terminationBehavior":"force_continue"` on `PostInvocation`).
4. Always emit valid JSON (`{"decision":"allow"}` on `Stop`, `{}` otherwise) and exit 0.

A message left `written` by an `agy:` writer whose claim is free becomes `unknown` (`interrupted_while_writing`). A message left `written` by an `agy-hook:<pid>:<conv>` writer stays in flight while `<pid>` is alive so hooks confirm it, and becomes `unknown` (`interrupted_while_writing`) if `<pid>` exits.

## Fallback through Rex

### Readiness proof

`roar ready` runs this proof, and every fallback attempt runs it too.
All readings are fresh, inside a 2-second window. The first verdict wins.

1. **Refuse, dead pane.** A Rex call returns not found (exit 3), `process.last_exit` is set, or there is no foreground process.
2. **Refuse, wrong program.** The foreground process is not `claude` (by `invoked_path` or `argv0`) or `codex` (by `script` or `path`) or `devin` (by `path` or `argv0`; Devin runs from `~/.local/share/devin/cli/_versions/<version>/bin/devin`) or `agy` (by `path` or `argv0`), or its PID differs from the PID recorded when the message was stored.
3. **Unknown, wait.** There is no `program_status` record, its owner's PID or name differs from the foreground process, or its app is not `claude-code`, `codex`, `devin` or `antigravity` (for `agy`). This covers startup, the folder-trust dialog (Devin's too), and a stale record left by a killed agent.
4. **Status.** For Claude and Antigravity, `working` means busy, wait. For Codex and Devin, `working` goes on to step 5: an empty composer then gives verdict empty with reason `mid_turn`. `blocked`, `error`, or any other value means unknown, wait.
5. **Composer, for `idle` or `done`, and for a Codex or Devin `working`.** Read the screen with `format` (VT, `extra_cursor`):
   - a hidden cursor means unknown, wait;
   - a cursor row that does not start with `❯` (Claude), `›` (Codex), `❭` (Devin) or, for Antigravity only, `>` means unknown, wait. The ASCII `>` counts only for `agy`, because a quoted line in another agent's draft also starts with `> `;
   - the marker is followed by a space, or ends the row: a fresh agy trims the blank cells after an empty `>`;
   - a cursor column other than 3 (1-based) means draft, wait;
   - text after the marker, or on continuation rows, that is not placeholder text means draft, wait. Claude and Codex draw placeholder text dim (SGR 2). Devin draws it in the foreground colour `38;2;124;124;124` and typed text in the default colour. Only that exact grey counts, and only for Devin: if a theme changes it, the placeholder reads as a draft and Roar waits.
   - Otherwise the composer is empty.

Roar never reads composer text to decide whose draft it is. It asks only whether any non-placeholder text exists.

The status check comes first because a mid-turn composer looks empty. Claude and Antigravity queue input typed mid-turn, so Roar waits for rest; a busy Antigravity is reached natively instead. Codex and Devin keep their composers live during a turn, and Enter adds the input to the running turn, like a native steer. Their turns can run for tens of minutes, so waiting for rest held most messages (Evidence). The dim-text check comes after the cursor check because a draft with its cursor moved home passes the cursor check.

### Typing sequence

1. Take the message lock, then the pane lock (`panes/<block>.lock`). If another attempt holds the pane, hold the message as `pane_busy`. Run the proof. Record the foreground PID.
2. Set the message to `submitting`.
3. Paste the rendered message (header and body) with `block.event` `paste`, in pieces of at most 32 KiB. Rex brackets each piece, so newlines stay in the draft. `rex send` writes raw bytes and is not used for the body. Before pasting, every control character except newline and tab becomes a visible symbol (ESC shows as `␛`), and a carriage return becomes a newline. So a body cannot end the bracketed paste with `ESC [201~` and press keys.
4. Run steps 1 to 4 of the proof again, bound to the recorded PID, within the same 2-second freshness bound. The composer now holds our text, so step 5 does not apply. For a `mid_turn` attempt, first wait up to 2 seconds for the composer to show our text. If it never does, set `unknown` with `paste_not_seen` and send no Enter. Any one of these shows our text:

   | Composer shows | Why it happens |
   | --- | --- |
   | Text that starts with the message's first line, which carries `[roar <id>` | A paste that fits the composer. The ID tells our paste from an earlier prompt that the transcript shows with the same marker. |
   | A tail of the message, at least 32 non-space characters | Codex caps its composer's height and scrolls a long paste to its end, so the header leaves the screen. It draws a dim `↑` for the hidden rows. |
   | Any typed text | Codex folds a paste over 1000 characters into one placeholder, `[Pasted Content <n> chars]`. |

   The composer's text is the marker row plus the indented rows below it, read up from the cursor. Blank rows do not end it: a paragraph break draws one, and Codex leaves the cursor on a blank row below a scrolled paste. Any other row ends the search. Dim and placeholder cells are not text, and whitespace is ignored, because the agent wraps lines where it likes. The composer was proved empty and the pane is locked, so a tail of our text in it is our paste.
   Before 2026-11-03 Roar read only the header on the marker row. A Codex paste of about 900 characters scrolled the header away, so Roar set `paste_not_seen` and left the text as a draft. Every later message for that pane then held as `no_marker` or `behind` until someone pressed Enter. On Baroni one such draft held 98 messages for four hours.
5. Send `enter` with `rex send-key`.
6. Wait up to 5 seconds for a report made after Enter, by the same process with the agent's app, in state `working`, `done` or `blocked`. A fast turn can go from `working` to `done` between two readings, so `done` counts. A `working` report from before Enter does not: that turn may have begun on its own. If one arrives, set `submitted` with proof `rex_submit`. Even then the report cannot prove which input started the turn.
   For a `mid_turn` attempt the turn is already running, so the agent may send no new report. Codex sends none; Devin reports `working` again (`Thinking`). There an empty composer within the same 5 seconds also counts, while the same process still reports `working` or `done`. Set `submitted` with proof `rex_steer`. The text left the composer, and the agent took it into the turn.

Each proof outcome has a reason that `roar ready` and `roar status` show:

| Verdict | Reasons |
| --- | --- |
| empty | `empty`, `mid_turn` (Codex and Devin) |
| wait | `busy`, `modal`, `no_status`, `stale_status`, `foreign_status`, `cursor_hidden`, `no_marker`, `no_cursor`, `draft`, `probe_failed`, `stale_probe` |
| refuse | `dead_pane`, `wrong_program`, `owner_changed` |

A message can also be held before the proof runs: `native_adapter` (a Claude channel owns the pane) and `pane_busy` (another attempt holds the pane lock).

The unknown reasons are `paste_failed`, `paste_not_seen`, `changed_before_enter`, `enter_failed`, `no_turn_started`, and `interrupted_while_typing`.

The watcher follows `rex events --all`, which is the only server-wide stream that carries block events, and retries a pane's oldest held message on `program_status_changed`, `process_changed`, or `child_exited`. It also sweeps every held message every 30 seconds, for events it missed, and once 2 seconds after each (re)connect of the stream. Rex sends nothing when the stream connects, so without that catch-up sweep a pane that came to rest between the first sweep and the connection waited up to 30 seconds. It delivers one message per pane per pass, because a delivered message starts a turn and the next would only be held as busy. To find held messages it reads only each message's `state.json`, not the envelope.

If anything fails or changes after step 3, stop without Enter and set `unknown`. The pasted text may now sit in the composer as a draft. Roar does not try to clear it, because it cannot prove that the draft is its own.

The pane lock is held from step 1 until the attempt ends, and also covers native Codex delivery. Message locks alone cannot stop a race: two messages for one pane hold two different locks, and both could pass the proof and paste into one composer.

Rex has no compare-and-write. A short gap always exists between the last probe and the write. The pane lock closes that gap only between Roar's own attempts, not against the operator typing.

## Across hosts

The recipient's host owns the message. The sender's host keeps only a `sent/` record.

`roar send` to a pane on another host runs `roar enqueue` there in a detached Rex block.
A detached block belongs to a session but sits in no window, so the operator's app shows nothing.

```text
rex -S <endpoint> api call session.new_block
  session_id: <the recipient host's roar-relay session>
  flavor:     com.superlogical.terminal.shell
  options:    shell "none", login false, exit {on_completion: false},
              size {columns: 4000, rows: 50},
              command [/bin/sh, -c, exec "$HOME/.local/bin/roar" "$@", roar, enqueue, --sha256, <digest>]
```

1. `roar enqueue` puts its terminal in raw mode and prints `ROAR-READY`.
2. The sender waits for that marker on the block's screen, then writes the base64 envelope with the block's `write` method, in chunks of at most 48 KiB, then the end marker `#END#`.
3. `roar enqueue` checks the digest (exit 6 on a mismatch), refuses an envelope for another host (`wrong_host`), stores the message, runs one delivery pass, and prints `ROAR-RESULT <id> <state> <reason>`.
4. The sender polls the block's `process` method until `last_exit` is set. The session ID is required: a detached block is not found without it.
5. The sender reads the screen with `rex capture --trim --unwrap` and closes the block with `block.close`.

| Exit | Meaning |
| --- | --- |
| 0 | Stored, or a duplicate of a stored message |
| 2 | Refused; the reason is the last `roar:` line on the screen |
| 6 | The envelope arrived damaged; the sender retries |
| 126, 127 | Roar is not installed there: `no_roar_on_host` |

Rules:

- `login false` is required. Otherwise Rex runs the command under `/usr/bin/login`, which reports exit 0 whatever the command returned.
- Rex refuses any single API call over 64 KiB. So the envelope cannot travel as one argument; it streams through the terminal in chunks.
- Raw mode is required. Canonical terminal input limits line length. The ready marker exists because input written before raw mode would pass through canonical mode.
- The remote command uses an absolute path, because a detached block's PATH lacks `~/.local/bin`. The default is `$HOME/.local/bin/roar`; the sender's `ROAR_REMOTE_BIN` overrides it.
- The block is 4000 columns wide, and the screen is read unwrapped, so result lines never break.
- Each host keeps one Rex session for these blocks, labelled `roar-relay`. It is not `roar`, because a project named roar already has a session by that label. Roar creates it on first use.
- Rex authenticates the caller as a Tailscale principal, so Roar adds no network listener and no host key.
- A lost answer is an unknown outcome. `roar send` retries twice with the same envelope, and the receiver dedupes by ID. Once one try may have landed, a later failure leaves the outcome unknown, and `roar send` prints `<id> unknown remote_outcome_unknown` rather than refusing.
- A remote send gets 2 minutes plus 1 second per 48 KiB write of its base64 payload. A 12 MiB attachment needs about 340 writes, and on a loaded host each takes about a second, so the 2 minutes every other command gets ran out mid-upload.
- `roar status` for a message held on another host runs `roar status --porcelain <id>` there the same way. Each line reads `ROAR-STATUS <id> <state> <detail> <proof> <boundary>`, with `-` for an empty field.
- A reply goes back through the endpoint stored in the original envelope's `from` address.

`roar install <host-label>` copies the running binary to `$HOME/.local/bin/roar` on a host with the same operating system and architecture. `--binary <path>` copies another build instead, so a Mac can provision a Linux host. Roar reads the operating system and architecture from the binary's own Mach-O or ELF header, not from the running process, and compares them with `uname -sm` on the host. On a mismatch it refuses and prints the `GOOS=… GOARCH=… go build` command that makes the right binary. It streams base64 to `base64 -d` through the terminal in canonical mode, with echo off, in 76-character lines.

Fallback typing always runs on the recipient's host, against its local Rex server.

## Worked examples

**Claude to idle Codex, same host.**
The sender runs `roar send other-session "Tests pass on main."`.
`roar send` resolves the label to one block and stores the message as `queued`.
The recipient pane's binding names its thread, and Rex reports the same TUI PID, so the binding is live.
`roar send` connects to that Codex home's daemon, reads the thread as `idle`, and calls `turn/start`. The call succeeds.
The message becomes `read` with proof `codex_turn_start`, and `roar send` prints `<id> read`.

**Request to a busy Claude.**
The Claude adapter sees a new `request`. Rex reports the agent `working`, so the adapter holds it.
When Rex emits `program_status_changed` to `done`, the adapter writes the notification.
The transcript shows a `user` record with the message ID. The message becomes `read`, boundary `turn`.

**Fallback into a pane with a draft.**
The recipient's Claude started without the channel flag, so no adapter lock is held.
`roar send` runs the proof: status `idle`, the marker row, the cursor at column 19. The verdict is draft, wait. No watcher runs, so it starts one, then exits 0 with the message held.
The operator submits the draft. Status goes `working`, then `done`.
On that event the watcher's proof finds an empty composer. It pastes, probes again, presses Enter, and sees `working`. The message becomes `submitted`. At its next check nothing is held, so the watcher exits.

**Native attempt with an unknown outcome.**
`roar send` writes `turn/start` to the Codex daemon, then the connection drops before the result.
The message becomes `unknown`. No fallback runs, even though the pane later looks empty.
`roar status` lists it. The operator checks the conversation and runs `roar resolve <id> --read` or `--requeue`.

**Composing commands.**
`roar ready other-session && roar send other-session "Ready for review."` sends only to an agent at rest.
`roar inbox --json | jq -r '.[].id' | xargs -n1 roar read --mark` reads and marks every waiting message.

## Acceptance criteria

These drive the tests. Each one is covered; the test names are listed after the criteria.

1. A native send to an idle Claude reaches `read` with boundary `turn`. One sent while Claude is mid-tool reaches `read` with boundary `mid_turn`.
2. A meta value that is not a string is refused before writing.
3. `roar mcp` declares no channel and takes no adapter lock when its parent lacks the exact flag.
4. After `/clear`, Claude receipt still matches in the new transcript.
5. A native send to an idle plain `codex` reaches `read` through `turn/start`. One sent while busy uses `turn/steer` with the newest in-progress turn. A steer rejected because the turn ended is sent once more.
6. After `/new` in Codex, a message goes to the new thread, never the old one.
7. A Codex disconnect after the write leaves the message `unknown`, and no fallback runs. A binding whose PID is not the pane's foreground PID, or whose thread is not loaded, sends nothing and falls back.
8. `roar ready` returns the right verdict for each state: empty, draft, draft with cursor home, working, permission prompt, trust dialog, shell, killed agent with a stale status record, exited pane, closed block.
9. Fallback into an empty Claude or Codex composer reaches `submitted`. A changed proof between paste and Enter leaves `unknown` and sends no Enter.
10. Killing any command or adapter at each state change recovers to the documented state with no duplicate delivery.
11. Two deliverers racing on one message deliver it once.
12. A cross-host send dedupes on retry with the same key, and opens no window on either host.
13. Attachments arrive with their message, on the same host or across hosts, and an oversized set is refused.
14. Every rendered message carries one header line, and a sender cannot forge a second header. `roar send` prints the delivery outcome, waiting through a native adapter's delivery.
15. `roar setup` installs the skill in every config root, rewrites a stale Roar-written copy, and leaves an operator's symlink or unmarked file untouched. It registers the MCP server and appends the hook group once each, keeps existing hook groups in order, and goes on past a failed root.
19. `roar hook codex` writes the pane's binding and prints nothing, only when the pane's foreground process is its ancestor. Outside a Rex pane, or with an inherited pane, it writes nothing.
17. A turn on a Codex side thread does not mark the bound thread busy. A delivered message shows no earlier retry error.
18. A bare window or pane label from any session resolves to its pane, and `session/window` and `window@session` resolve too. A label used in two sessions is refused as ambiguous.
20. With no matching label, `codex@session` and `claude@session` name the pane running that agent, and `left@session`, `right@session`, `top@session` and the other position hints name panes by their place in the tab. A label wins over a hint. A hint that names several panes follows the usual rule: the only agent pane wins, else it is refused as ambiguous.
21. A `host-label:` prefix that is this machine's own name, in any case, resolves locally.
22. `peer` names the other pane in the sender's window, for `roar send` and `roar ready`. Among several, the only agent pane wins; a pane alone in its window has no peer.
23. A command with `CODEX_THREAD_ID` is placed by its thread: a live binding, else proof from the newest message written into a Codex pane, else an inherited pane that is its ancestor. Otherwise it is refused with `unbound_codex_thread`. `roar bind codex` binds a thread only to a pane whose foreground Codex has the given PID, and never takes a thread from a pane whose binding is still live.
24. Two messages delivered to one pane at once never share a composer: one attempt holds the pane, and the other is held as `pane_busy`.
25. A request reaches Claude only on its own Claude's record of rest, one request per report. A fallback submit counts only on a report made after Enter by the same agent showing a turn.
26. Typed delivery shows control characters as symbols. Sender fields and attachment names with control characters are refused. Attachments and the message count fall under host limits. A store entry outside its own box or ID is not loaded. Setup refuses a hook path with control characters. The install writes through `mktemp`. A remote `$HOME/` path is literal. A Codex socket must be a user-owned socket in a private directory.
16. A real Claude and a real Codex that receive a request answer it with `roar send --reply`.
28. Typed delivery into a Codex or Devin pane that reports `working` with an empty composer reaches `submitted` with proof `rex_steer`, and `roar ready` gives `empty` with reason `mid_turn`. A Claude pane that reports `working` is still held as `busy`. A paste that never shows in the composer leaves `unknown` with `paste_not_seen` and sends no Enter.
29. `roar install` checks the header of the binary it copies. `--binary` copies the named build. A mismatch is refused with the build command. `-h` or `--help` after any command prints the usage.
30. An unknown host prefix that contains a dot is used as the endpoint.
31. An ambiguous pane list names each candidate's agent.
33. Antigravity CLI is an agent: `agy@session` names its pane, an empty `>` composer at rest is empty (also with nothing after the marker), a draft waits, and a working agy waits for typed delivery. The `>` marker counts only for agy. A permission prompt reports `blocked` and waits.
34. `roar bind agy` in an agy pane validates the conversation through `GetConversation`, resolves a subagent to its `rootConversationId`, writes a 0600 binding, prints `bound <block>`, and never prints the token. Outside agy, or with an inherited pane, it binds nothing and exits 2. Any `roar` command run with `ANTIGRAVITY_CONVERSATION_ID` binds silently.
35. With a live binding, an idle agy receives messages through `agentapi send-message` as `read` (`agy_send_message`, `turn`) when Rex reports no modal (`idle`, `done`, or `working`) and `GetConversation` reports `RUN_STATE_IDLE`. Running conversations hold as `agy_running` for hooks and gap retries; modals, cancelling, and transient rejections hold without deleting the binding; stale tokens unbind and hold; garbled replies leave `unknown`. Unbound agy panes hold as `unbound_agy` and never use typed fallback.
42. `roar hook agy` injects a one-time bind reminder on unbound `SessionStart` (skipping `/roar-bind`), ignores subagents, follows root conversation switches, injects queued messages on `PreInvocation` and `PostInvocation` (`force_continue`), confirms receipt from `transcriptPath`, and on `Stop` returns unconfirmed writes to `queued` and wakes `roard`. `roar setup` installs the native Antigravity plugin and writes the `antigravity` block in `tools.d/roar.json`.
36. A paste whose text has a paragraph break is recognised in a working Codex composer and reaches `submitted` with `rex_steer`. A transcript row that shows an earlier message never counts as our paste.
37. A watcher whose binary was replaced restarts with the new binary. A rename and a rewrite in place both count; a missing file does not.
38. A message's record lists each change of state or hold reason, and keeps the last 32.
39. A remote send's deadline grows with its attachments. After a try that may have landed, `roar send` reports `unknown` with the message ID.
40. `roar panes` reports each pane's agent, delivery path, readiness and queued count. A Codex binding without a reachable daemon thread shows as `typed` with a note.
41. `roar setup` writes `~/.config/burns/tools.d/roar.json` with the channel server, the MCP server, and the Codex hook command exactly as in `hooks.json`. A second run reports `ok`.
32. Devin CLI is an agent: `devin@session` names its pane, an empty `❭` composer at rest is empty, a draft (also with the cursor home) waits, and a working Devin with an empty composer takes the message mid-turn. Only Devin's own grey is placeholder text.
27. A send that holds a typed message starts a watcher, unless one runs. The watcher delivers the message when the pane comes to rest, without another command, then exits. A watcher started while another runs exits at once. A watcher exits once no queued message lacks a native adapter.

| Criteria | Tests |
| --- | --- |
| 1, 4 | `TestLiveClaudeChannel`; `TestDeliverAcceptReceive`, `TestMidTurnReceipt` |
| 2, 3 | `TestMetaValidation`, `TestGuardRefusesWithoutFlag` |
| 5, 6, 7 | `TestLiveCodexChannel`; `TestIdleThreadStartsTurn`, `TestBusyThreadIsSteered`, `TestStaleSteerIsSentAgain`, `TestDisconnectAfterWriteIsUnknown`, `TestRejectedCallHolds`, `TestStaleBindingFallsBack`, `TestUnloadedThreadFallsBack` |
| 8 | `TestComposerStates`, `TestProcessGates`, `TestStatusGates`, `TestScreenGates`, `TestReadyExitCodes` |
| 9 | `TestSubmitsIntoEmptyComposer`, `TestChangeBetweenPasteAndEnterLeavesUnknown`, `TestLiveClaudeFallback`, `TestLiveCodexFallback` |
| 10 | `TestCrashedSubmitterSettlesToUnknown`, `TestRecoveryAfterWriterChange`, `TestCrashedCodexWriterSettlesToUnknown` |
| 11 | `TestRacingProcessesClaimOnce`, `TestRacingDeliverersSubmitOnce` |
| 12 | `TestEnqueueStoresAndDedupes`, `TestRunOpensNoWindow`, plus the live cross-host run in Evidence |
| 13 | `TestSendWithAttachments`, `TestEnqueueCarriesAttachments`, `TestPutWithFilesRejectsMismatch` |
| 14 | `TestHeaderCannotBeForged`, `TestSendInboxReadStatus`, `TestSettleWaitsForTheAdapter` |
| 15 | `TestInstallWritesSkill`, `TestInstallRewritesStaleCopy`, `TestInstallLeavesOperatorCopy`, `TestFindRoots`, `TestSetupCodexHome`, `TestSetupClaudeRoot`, `TestSetupGoesOnPastAFailedRoot` |
| 19 | `TestHookCodexBindsOwnPane`, `TestHookCodexIgnoresInheritedPane`, `TestHookCodexOutsidePane` |
| 16 | Live run in Evidence (Codex shown; Claude awaits an operator-accepted channel prompt) |
| 5, 6 live | `TestLiveCodexChannel` needs a Codex home with a trusted Roar hook. Idle and busy delivery were shown by hand (Evidence); `/new` awaits the trusted hook. |
| 18 | `TestResolveWindowAndPaneLabels`, plus the live run in Evidence |
| 20 | `TestResolveAgentAndPositionHints`, `TestPositions` |
| 21 | `TestOwnHostPrefixIsLocal`, plus the live run in Evidence |
| 22 | `TestPeer`, `TestSendToPeer`, plus the live run in Evidence |
| 23 | `TestCodexThreadIdentity`, `TestDeliveredIDs`, `TestCodexBindingByThread`, `TestBindCodexAtLaunch`, `TestBindCodexRefuses`, `TestBindCodexThreadInOnePane`, plus the live run in Evidence |
| 24 | `TestRacingMessagesShareNoComposer`, `TestHoldsWhilePaneLocked` |
| 25 | `TestClaudeStatus`, `TestRequestsReleaseOneAtATime`, `TestRequestWaitsForRest`, `TestTurnEvidence` |
| 26 | `TestTerminalSafe`, `TestValidate`, `TestHeaderCannotBeForged`, `TestLimitsCountAttachmentsAndMessages`, `TestGetChecksWhereTheMessageLives`, `TestHookCommandQuoting`, `TestInstallScriptIgnoresPlantedSymlink`, `TestRoarCommandKeepsHomePathLiteral`, `TestDialChecksTheSocketDirectory` |
| 17 | `TestDeliveryClearsEarlierReason` (the side-thread case no longer applies: delivery reads the bound thread's own status) |
| 28 | `TestComposerStates`, `TestDrafted`, `TestSteersIntoBusyAgent`, `TestHoldsWhileBusyOrModal`, `TestPasteNotSeenLeavesUnknown`, `TestReadyExitCodes`, `TestLiveCodexMidTurn` |
| 29 | `TestBinaryPlatform`, `TestInstallRefusesWrongPlatform`, `TestHelpAfterCommand` |
| 30 | `TestDottedHostPrefixIsEndpoint` |
| 31 | `TestAmbiguousListsAgents` |
| 32 | `TestComposerStates`, `TestDrafted`, `TestDevinPlaceholderColour`, `TestAgentNames`, `TestResolveDevinHint`, `TestSubmitsIntoEmptyComposer`, `TestSteersIntoBusyAgent` |
| 33 | `TestComposerStates`, `TestDrafted`, `TestAgyMarkerOnlyForAgy`, `TestAgentNames`, `TestResolveAgyHint`, `TestSubmitsIntoEmptyComposer`, `TestHoldsWhileBusyOrModal` |
| 34 | `TestBindAgyOwnPane`, `TestBindAgySubagentBindsRoot`, `TestAgyCommandBindsSilently`, `TestBindAgyRefusesOutsideAgy`, `TestBindAgyIgnoresInheritedPane`, `TestBindingKeepsTokenPrivate` |
| 35 | `TestAgyIdleIsTurn`, `TestAgyWorkingHoldsForHooks`, `TestAgyWorkingWithIdleRunStateDelivers`, `TestAgyRunStateGatesIdleDelivery`, `TestAgyModalHolds`, `TestAgyBadTokenUnbindsAndHolds`, `TestAgyTransientRejectAndNotFoundKeepBinding`, `TestAgyGarbledIsUnknown`, `TestAgyDeadBindingDeletedAndHoldsUnbound`, `TestAgyUnboundNeverTypes`, `TestPruneAgyDropsExited`, `TestCrashedAgyWriterSettlesToUnknown`, `TestAgyHookWriterSettlesOnlyWhenPIDExits` |
| 42 | `TestGetConversationAndReachable`, `TestSetupAgyPlugin`, `TestSetupAgyLeavesOperatorPluginUntouched`, `TestHookAgyOutsideOrInheritedPaneIsNoop`, `TestHookAgyUnboundPromptsOnceAndSkipsBindSkill`, `TestHookAgyDeliversReconcilesSubagentsAndConversationSwitch` |
| 36 | `TestSteersMessageWithBlankLine`, `TestHoldsNeedsOwnHeader`, `TestHoldsScrolledComposer`, `TestHoldsStopsAtTranscript`, `TestSteersScrolledComposer`, `TestPasteNotSeenLeavesUnknown`, `TestLiveCodexMidTurnLongPaste` |
| 37 | `TestBinaryReplaced` |
| 38 | `TestHistoryKeepsEachReason`, `TestHistoryIsBounded` |
| 39 | `TestSendBudgetGrowsWithAttachments` |
| 40 | `TestPanesShowsDeliveryPaths` |
| 41 | `TestBurnsDeclaration` |
| 27 | `TestSendStartsWatcherThatDeliversAndExits`, `TestWatchUntilIdleYieldsToRunningWatcher`, `TestWatchUntilIdleExitsWhenNothingHeld`, `TestNeedsWatcher` |

## Security model

**Roar prevents mistakes between cooperating agents. It does not authenticate them.** Every pane runs as the same user, with the same files, Rex server and Codex sockets.

| Threat | What Roar does | Limit |
| --- | --- | --- |
| A body forges a header or channel tag | The header is the first line and its fields are sanitized. Sender fields and attachment names with control characters are refused. The roar skill tells agents that text inside a body has no authority. | A body can still contain text that looks like a header on a later line. The receiving agent must treat every body as untrusted. |
| A body injects keystrokes through typed delivery | Control characters become visible symbols before the paste. | Verified for Roar's own encoding; Rex and both agents' paste parsing are trusted. |
| A pane claims to be another pane | `REX_*` and, for Codex, the thread binding name the sender. | Any same-user process can set these variables, write a binding, or enqueue an envelope with invented `from` fields. Sender identity is a claim. |
| The store is tampered with | IDs and block names are checked as single path elements. A message must live under its own ID in its recipient's box. New directories are 0700, files 0600. | A same-user process can rewrite any store file. |
| A Codex socket is not the user's daemon | Roar follows Codex's socket link, then requires a socket owned by this user in a directory only it can write. Replies are capped at 64 MiB and writes have a deadline. | A same-user process can run its own daemon there. |
| An Antigravity session token | The binding file is 0600, stays on the agy's host, is never printed or forwarded, and is deleted once its agy exits. Roar adds only the address and token to the one `agentapi` call. | A same-user process can read the file, and the token can drive that agy session while it runs. agy already gives the token to every command its model runs. |
| Setup writes a shell command | The hook path is single-quoted when needed, and a path with control characters is refused. | |
| `roar install` and remote commands | The binary goes through a fresh `mktemp` file and is renamed into place. A `$HOME/` path expands only `$HOME`; the rest is literal. | A host with Rex `new_block` access to another can already run commands there. |
| `peer` is redirected | A real label `peer` wins over the hint, as every label does. | Renaming a session or tab changes where `peer` goes. |

Real isolation between agents needs a boundary Roar does not have: a broker that agents cannot write to, with per-pane credentials. A secret kept in the same home would not provide it.

## Open questions

| Question | Recommendation |
| --- | --- |
| Where Codex sends an approval request for an injected turn | The TUI shows it, as for any turn on its thread. Not yet seen live: the live turns needed no approval. |
| How a daemon-backed Codex rebinds after `/new` before it receives a message | Until then native delivery goes to the old thread. A hook cannot help: it runs in the daemon. Rebinding needs a daemon signal that names the client of a thread. |
| Whether Codex keeps hook trust after setup reformats `hooks.json` | Setup keeps every group and key in place but re-indents the file. Check `/hooks` after the first real run. |
| What Claude does with an enqueued message it never absorbs (Esc, turn error) | Leave it `accepted` and show its age |
| agy asks before it reads the roar skill, which lies outside its workspace, and before it runs `roar bind agy` | The approvals are agy's own gates. An operator can choose "always allow" for commands that start with `roar`. Roar does not write agy's permission settings. |
| `agy agentapi` is not in `agy --help` and has no public documentation | It worked on agy 1.4.10. A changed reply shape reads as not JSON, so the message becomes `unknown` and is never sent twice. Recheck after agy updates. |
| Program status kinds `question` and `auth` were not seen live | The proof treats every `blocked` as wait, which is safe |

## Evidence

Live probes on 2026-10-27 used Claude Code 2.1.311, Codex CLI 0.164.0, and two Rex servers (0.0.1793047680 and 0.0.1792787366). Probes on 2026-10-28 used Claude Code 2.1.312 and Codex CLI 0.164.0 with daemon 0.165.0. Rows that name `roar claude` or `roar codex` describe the former wrappers.

| Finding | How it was shown |
| --- | --- |
| A channel server named `roar` works with the equals-form flag | Live: message delivered and answered |
| Mid-turn channel messages arrive as untrusted information | Live: `absorbed_mid_turn` record and system-reminder wrapper |
| A non-string meta value drops the notification silently | Live: emitted, no transcript record |
| The sessions file follows `/clear`; the child's environment does not | Live |
| The MCP child and the Codex TUI inherit `REX_SESSION` and `REX_BLOCK` | Live |
| A second Codex client's `turn/start` renders in the TUI | Live |
| A `turn/start` to the pre-`/new` thread succeeds but is invisible | Live |
| A Codex turn runs after the client disconnects | Live |
| Claude and Codex emit OSC 7501 status natively | Live: `program_status` records with owner PID, locally and remotely |
| A draft leaves status `idle`; a mid-turn composer looks empty | Live |
| A draft with the cursor at home passes a cursor-only check | Live |
| `rex send` returns 0 on an exited keep-open pane | Live |
| `rex send` never brackets; `block.event` paste does | Live: raw bytes read in a raw-mode pane |
| Rex IDs resolve only on their own server | Live: exit 3 across servers |
| Cross-host inspect, send, events, and detached blocks work both ways | Live: 120 to 300 ms per call |
| A detached block runs a command on a remote host with no new window and reports its exit code | Live: exit 5 read back in 0.26 s; window count unchanged |
| Without `login false`, a detached block reports exit 0 for a command that failed | Live |
| Rex refuses an API call over 64 KiB | Live: `control message too large ... limit is 65536` |
| A raw-mode block receives a streamed payload intact | Live: 1 MiB locally in 0.55 s; 1 MiB remote in 4.1 s and 4 MiB in 16.8 s, digest verified. Each 48 KiB chunk was one CLI call. |
| Rex has no durable application inbox | `help.all` and `rex actions` list none |
| Fallback delivers into real Claude and Codex, and a later draft holds the next message | Live test: both agents answered the typed message |
| `roar claude` delivers natively: idle as `turn`, during a tool call as `mid_turn`, a request held while working, receipt after `/clear` | Live test against Claude Code 2.1.311 |
| `roar codex` delivers natively: idle as `turn/start`, while working as `turn/steer`, after `/new` into the thread the TUI shows | Live test against Codex 0.164.0 |
| Cross-host send, remote status, a reply back, and fallback into real Claude on the other host | Live: send 1.9 s (held as `wrong_program` in a shell pane), status 0.6 s, the reply landed in the sender's inbox, fallback `submitted` in 1.7 s and Claude answered |
| `roar install` copies a 9.9 MB binary across hosts | Live: 49 s |
| A detached block's PATH lacks `~/.local/bin` | Live: it held only the Rex server's directory and the system directories |
| Codex reports `idle`, then works briefly during startup | Live: the proof held a message as `busy` 1 s after the first `idle` |
| Rex runs pane commands in its server's login environment, not the caller's | Live: agents started without the caller's `CLAUDE_CONFIG_DIR` or `CODEX_HOME` |
| macOS may report either path of a hard-linked binary | A test agent hard-linked as `claude` and `codex` intermittently failed the owner-name check |
| Codex loads the roar skill for a bare `[roar ...]` header and answers with `roar send --reply` | Live, with no hint in the header: a `request` reached `read` (`codex_turn_start`). Codex read the 1,156-byte skill, replied in one command, and took the printed `queued wrong_program` without a `roar status` call. |
| Codex starts turns on a side thread to name the bound thread | Live, `ROAR_CODEX_TRACE`: `turn/started` and `turn/completed` on a second thread after the first answer. Before the fix the next message got `-32600 no active turn to steer`; after it, `read` on the first attempt. |
| Agents address panes by the Rex tab name | Live: Codex ran `roar send --request build ...` for a window labelled `build` in session `hello-claude` and got `no_such_target`. After the fix, `roar send build` reached `read` in that Claude. |
| An extra `roar status` call costs a whole model call | Live: Claude sent with `roar send`, then ran `roar status`; the second call re-read about 97k tokens of cached context |
| A launch installs the skill in the pane's config root, not the caller's | Live: the Rex pane had no `CLAUDE_CONFIG_DIR` or `CODEX_HOME`, so the skills landed in `~/.claude/skills/roar` and `~/.codex/skills/roar`, the roots those agents read |
| A plain `codex` TUI is a client of the shared daemon, and a second client's `turn/start` renders in it | Live: `thread/loaded/list` on `~/.codex-personal/app-server-control/app-server-control.sock` listed the pane's thread. `turn/start` showed the prompt in the pane, and Codex answered `probe ok`. `thread/status/changed` reported `active`, then `idle`. |
| A second client cannot `thread/resume` a thread the TUI holds | Live: `-32600 no rollout found` for a new thread with no turns. Delivery does not need it. |
| Claude loads a channel only from the launch flag | Claude Code 2.1.312 skips a channel server with `server <name> not in --channels list for this session`. `channelsEnabled` and `allowedChannelPlugins` are managed policy, not a way to turn a channel on. |
| Codex `SessionStart` fires on `startup`, `resume`, `clear`, `compact`, and `fork` | The hook input schema in the Codex 0.165.0 binary |
| `roar send` delivers to a plain `codex` through its daemon | Live: with the binding `roar hook codex` wrote for the pane, `roar send` printed `read` (`codex_turn_start`) and Codex answered `DAEMON OK`. A message sent 3 s into a `sleep 8` turn reached `read` as `codex_turn_steer`, `mid_turn`, and Codex took it into that turn. |
| `roar setup` changes only what differs, and keeps an operator's hooks | Run twice against a copy of `~/.codex-personal/hooks.json` under a throwaway `HOME`: the second run printed `ok` for every root. The only change to the file was Roar's group, appended last. `claude mcp add-json` wrote the server to `~/.claude.json` for `~/.claude`, and to `<root>/.claude.json` for the others. |
| Agent and position hints name panes in a real layout | Live, session `roar` with Claude left and Codex right, both panes labelled `shell`: `codex@roar` and `right@roar` named the Codex pane, `claude@roar` and `left@roar` the Claude pane, and `top@roar` was refused as ambiguous. `rex window ls --json` gives each tiled pane's `rect` as fractions of the window. |
| This machine's own name works as a host prefix | Live on Stiletto (host name `Stiletto.local`, Rex label empty): `roar ready stiletto:claude@roar` gave `wait: busy` for the Claude pane and `STILETTO:codex@roar` gave `empty` for the Codex pane. `Baroni:nonexistent-xyz` still resolved on Baroni, and `nohost:codex@roar` was still refused. |
| A daemon-backed Codex passes the daemon's pane to its commands | Live: the `~/.codex` daemon (PID 87299) carried `REX_BLOCK` of a closed session, so `roar send --reply` from the Codex pane in session `roar` failed with `no_such_message`, and its messages arrived from `?/7f826959`. The burns session saw the same. The thread's `thread/turns/list` items start with Roar's header. With the fix, `roar inbox` run with that environment and `CODEX_THREAD_ID` of the roar pane's thread listed that pane's inbox and recorded the binding (PID 7898); an unknown thread was refused with `unbound_codex_thread`. |
| Codex's daemon socket is a symlink | Live: `~/.codex/app-server-control/app-server-control.sock` links to a socket in `/private/tmp/codex-daemon-501/` (mode 0700). A first hardening that refused symlinks broke identity lookup through the real daemon; the check now follows the link and requires a private directory. With it, the roar pane's thread was bound again live. |
| A held message waited for the next send to its pane | Live on Stiletto, 2026-10-28: cop's Claude ran without `server:roar`, so each message to it was typed. `rm-01M60WRJJD9KPSTFETZKXW6KJF` stayed queued from 09:16:51 to 11:21:52 UTC and went out 130 ms after the send of `rm-01M613XF98JG6HW2C8H5DX60FP`, which stayed queued in its place. No watcher ran. |
| The watcher starts, delivers, and exits on its own | Live on Stiletto, 2026-10-28, Claude Code 2.1.312 (`--model haiku`, no Roar channel) in a Rex pane, mid-turn: `roar send` printed `queued busy` at 21:35:34, and a `roar-watch` block in `roar-relay` held `watch.lock`. At 21:35:56 Claude reported `done` and the message became `submitted` (`rex_submit`). Claude showed the header and answered. The watcher exited by 21:35:58 and its block closed. |
| Busy Codex panes held most messages | Reported 2026-10-30 from Baroni: 26 of 32 replies to Codex panes (GPT-6.1-Sol, goal-mode turns) sat `queued busy` for tens of minutes. A Baroni pane showed `• Working (8m 00s • esc to interrupt)` above an empty `› Ask Codex to do anything` composer, and Rex reported `working`. The panes had no live binding: the Roar hook was untrusted ("3 warnings"), and a daemon-backed Codex binds only after it receives a message. |
| Typed input joins a running Codex turn | Live on Stiletto, 2026-10-30, Codex 0.165.0: 10 s into a `sleep 30` turn, `roar ready` gave `empty: mid_turn`. `roar send` printed `submitted` with proof `rex_steer`. The message showed in the transcript during the turn, and Codex ended that same turn with `FIRST STEERED`. `TestLiveCodexMidTurn` repeats this. |
| A Codex modal can report `working` | Live, same Codex: its hook-review screen reported `working` while its selected row began with `› `. The cursor was hidden, so the proof gave `wait: cursor_hidden`. |
| Devin CLI takes typed delivery | Live on Stiletto, 2026-10-30, Devin CLI 3000.11.92, in a trusted directory: `roar ready` gave `empty` at rest, `wait: draft` with a draft and with the cursor moved home, and `empty` once cleared. `devin@<session>` resolved. `roar send` printed `submitted` (`rex_submit`). Devin answered by running `roar send --reply`, which stopped at its permission prompt, where Roar gave `wait: modal`. The fixtures in `internal/ready/testdata/devin-*.vt` come from this pane. |
| Typed input joins a running Devin turn | Live on Stiletto, 2026-10-30, Devin CLI 3000.11.92 (`--permission-mode smart`): during a `sleep 30` turn the composer showed the grey placeholder `Guide Devin while it works`, and `roar ready` gave `empty: mid_turn`. `roar send` printed `submitted` with proof `rex_steer`, and Devin ended that turn with `SECOND STEERED`. The cop session had asked Roar to wait for rest, as for Claude; this test showed Devin takes the input into the turn, so Roar treats it like Codex. |
| A Mac can provision a Linux host | Live: `roar install colonelk-rex.tail4f2cce.ts.net` from Stiletto was refused before any write, with `host is "Linux x86_64", the binary is "Darwin arm64"` and the `GOOS=linux GOARCH=amd64` build command. `roar ready colonelk-rex.tail4f2cce.ts.net:stance` resolved on Colonelk, a host with no `rex hosts` label on the sender. |
| `rex events` carries block events server-wide only with `--all` | Live: starting and ending a command in a new pane gave `process_changed` and `child_exited` on `rex events --all --json` and neither on plain `rex events --json`. The Rex events reference documents the same scopes. |
| Antigravity takes direct messages through its agent API | Live on Stiletto, 2026-10-30, agy 1.4.10, in a scratch session. From a plain shell, `agentapi send-message` failed with `ANTIGRAVITY_LS_ADDRESS is not set`, then with only the address with `missing CSRF token`. With the address and token the agy model had given its own command, an idle agy started a turn and answered `TWO RECEIVED`. Sent 4 s into a `sleep 25` command, it joined that turn and agy answered `THREE RECEIVED` before the sleep ended. The token was in neither the agy process's environment nor its arguments. |
| Antigravity queues typed mid-turn input | Live, same agy: text typed and entered during a `sleep 25` showed as `▸ TYPED MIDTURN ... (alt+m to send immediately)` above `Press up to edit queued messages`, not in the turn. |
| Antigravity's composer and prompt | Live, agy 1.4.10: an empty composer is a blue `> ` between two grey rules with the cursor at column 3 and no placeholder text. A draft `hello draft` is default-colour text with the cursor at column 14. The permission prompt's selected row also starts with `> `, but agy then reports `blocked` (kind `permission`) and hides the cursor. A banner above the composer (`esc to dismiss`) leaves the status `idle` and the cursor row unchanged. |
| Roar delivers to Antigravity end to end | Live on Stiletto, 2026-10-30, agy 1.4.10, scratch session `roar-agy-live`. A fresh agy first gave `wait: no_marker`: its empty composer row was a bare `>`, which the proof then learned. Unbound, `roar send` printed `submitted` and agy answered `TYPED OK`; while it asked to read the skill file outside its workspace, `roar ready` gave `wait: modal`. Asked by message, agy ran `roar bind agy` after one approval, and Roar wrote a 0600 binding. Then a send printed `read` (`agy_send_message`, boundary `turn`) and agy answered `NATIVE IDLE OK`. During its approval prompt for `sleep 25`, a send printed `queued modal`. After approval, a send printed `read` with boundary `mid_turn`, the watcher delivered the held one the same way, and agy listed both while the sleep ran. After the session was closed, one `roar deliver` deleted the binding. |
| A paste with a paragraph break stranded Codex queues | Store records on Baroni, 2026-10-30: `rm-01M666Z0V6` to merge-nav ended `unknown` with `paste_not_seen`, and its text, with a blank row before the body, stayed in the composer. The next message held as `no_marker` until someone pressed Enter. comm-claude saw the same in four panes on Baroni and Stiletto. `TestSteersMessageWithBlankLine` failed the same way before the header check. A working Codex shows "tab to queue message" under such a draft; Enter still steers it in, so Roar presses Enter, not Tab. |
| `-c` keeps a Codex TUI off the shared daemon | Live on Stiletto, 2026-10-31, Codex CLI 0.165.0 with daemon 0.166.0 on `~/.codex-personal`: a TUI started with no options, with `-m gpt-6.1-sol`, or with an initial prompt held a socket connection to the daemon. One started with `-c model_reasoning_effort=medium` held none. On Baroni, merge-nav's Codex, launched with that `-c`, held no daemon connection, and `roar panes` showed `codex_thread_notLoaded` for every pane launched that way. |
| The header check works on a real Codex | Live on Stiletto, 2026-10-31, Codex CLI 0.165.0: `TestLiveCodexMidTurn` steers a message with a paragraph break into a running `sleep 25` turn. With the old check it ends `unknown` with `paste_not_seen`; with the header check it reaches `submitted` (`rex_steer`), and the model answers `FIRST STEERED`. |
| A scrolled Codex composer hid the header | Store records on Baroni, 2026-11-03: messages of 702 and 550 characters with one or two `attached:` lines (about 900 rendered) ended `unknown` with `paste_not_seen` at 08:14 and 12:25. The second held 98 later messages until someone pressed Enter at about 17:05. Live on Stiletto, Codex CLI 0.166.0, the 12:25 message pasted again mid-turn: the composer showed only its last 10 rows under a dim `↑`, the header row was off screen, and the cursor sat on a blank row two rows below the text. The header check failed for all 5 seconds. Pastes over 1000 characters folded into `[Pasted Content <n> chars]` and passed. `TestLiveCodexMidTurnLongPaste` ends `unknown` with `paste_not_seen` on the old check and `submitted` (`rex_steer`) on the new one, and the model answers `STEERED`. The fixture `internal/ready/testdata/codex-scrolled-paste.vt` is that screen with the body's letters masked. |
| `roar bind codex` binds a daemon-backed Codex at launch | Live on Stiletto, 2026-11-04, Codex CLI 0.166.0 on `~/.codex-personal`: a new TUI in a scratch Rex session added one thread to the daemon's `thread/loaded/list` before any prompt. The pane's foreground was the native Codex binary, PID 47906, whose parent was Rex: the Node launcher replaces itself. Run from outside Codex with the pane's `REX_SESSION` and `REX_BLOCK`, `--pid 1` was refused with `pid_not_foreground`, and `--pid 47906` printed `bound`. `roar panes` showed path `codex_native`. A send to the thread, which had no turn and no rollout yet, printed `read` (`codex_turn_start`), and the model answered `BOUND OK`. A command with that `CODEX_THREAD_ID` and a wrong inherited pane resolved to the pane; an unknown thread gave `unbound_codex_thread`. |
| A large remote send failed with a misleading error | comm-claude on Colonelk, 2026-10-30: a send with a ~12 MiB part failed twice with `rex ls --json: context deadline exceeded`. The upload used up the 2-minute command deadline; the retry then failed at its first `rex ls`. |
| A new hook needs operator trust; a bypass is refused | `--dangerously-bypass-hook-trust` exists, but Roar never uses it, and an agent's attempt to was refused by its own safety check |

## Related documents

- Rex CLI guide: `rex __internal skill`.
- Rex program status protocol: the `com.superlogical.terminal.program_status` method, `rex api describe`.
- Rex server API: `rex api ls`.
