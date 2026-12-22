---
title: CLI reference
description: Every cflk command for the peer network, with its flags.
---

Code Flock home: [autarquico.github.io/codeflock](https://autarquico.github.io/codeflock/).

This page follows the specification of the peer network. For the flags of any command run `cflk <command> --help`; that output is the authority. `--json` prints JSON (errors too), and `--debug` shows the details of an error.

A `<job>` is an id like `job-abcde23456`. Commands on a remote Job carry the generation the caller expects, and the peer rejects them if the Job has moved.

| Command | What it does |
| --- | --- |
| `cflk peers [--json]` | Peers, whether they answer, their version, harnesses, number of Jobs and the quota of each harness (`QUOTA`; `quota` in `--json`) |
| `cflk peers upgrade` | Install a release of `cflk` on peers |
| `cflk ps [--peer p] [--json --usage]` | Jobs of all peers, or one. With `--json --usage` each Job also has `usage`, asked of its owner (at most 4 at once per peer); `--usage` without `--json` is refused |
| `cflk show <job>` | One Job, with a `tokens` row: the total and one per model the session spent; `no observable (<reason>)` when the session cannot be read, `error (<reason>)` when its owner did not answer |
| `cflk run [--on p\|any] [--harness h] [--branch b] -- "prompt"` | Start a Job on the current branch |
| `cflk screen <job>` | What its terminal shows now |
| `cflk transcript <job> [--follow] [--json] [--tools]` | The conversation of a Job: each message and tool call with its time, role and text, one JSON object per line with `--json`. A Job on another peer needs its owner to allow it with `[transcript] share = true` in `~/.config/cflk/config.toml` (`CF_TRANSCRIPT_NOT_SHARED` otherwise); a Job of this peer always works. `--follow` asks again every second while the Job runs or waits, and keeps following while it moves, then stops with a message saying where it landed (a round that falls in the brief window between the stop and the `moving` mark ends like a plain stop, without saying where); Ctrl-C does not touch the Job. `--tools` counts the calls by tool and outcome (ok, error, unknown) instead. A call whose result came on a later page prints with outcome `unknown`, and its result follows on its own line. If the owner's session changes under the reading, it starts over (printing again) at most 3 times |
| `cflk send <job> "text"` | Type into the agent |
| `cflk attach <job> [--read-only]` | Enter it |
| `cflk stop <job>`, `cflk resume <job>` | Stop it, resume it on the same peer |
| `cflk clean <job> [--force]`, `cflk clean --orphans` | Delete what a `moved`, `done`, `stopped`, `failed` or `lost` Job left here, after saving its summary to `history.jsonl`; refuses work nothing else holds (changes after sealing, commits no branch keeps) unless `--force`. `--orphans` deletes the start locks (`jobs/<id>.start`) that no Job and no running start holds |
| `cflk stats [--by harness\|peer\|repo] [--since 30d] [--json]` | How the Jobs of every peer went: success, active time, launches |
| `cflk move <job> --to p` | Move it and resume it on another peer |
| `cflk pull <job> [--finish [--push \| --pr [--title t] [--draft] \| --merge]]` | Bring it to this peer; with `--pr`/`--merge`, open its pull request and merge it |
| `cflk diff <job> [<job>] [--patch]` | Compare its work with where it started, or with another Job, without stopping them |
| `cflk eval <job> [--wait] [--timeout 10m] -- <command>…` | Run a command (without a shell) over a snapshot of its work, in a worktree apart on its peer, without stopping it; `--wait` exits 0 passed, 1 failed, 124 timeout, 125 error |
| `cflk eval <job> --show [<eval>]` | How an eval went (the last one without an id), with the end of its log |
| `cflk pull <job> --finish --eval [--eval-timeout 10m] -- <command>…` | Seal the work, run the command over exactly that commit on the Job's peer and bring it only if it passes; otherwise the Job is stopped again |
| `cflk fork <job> [--on <peer>\|any]` | Start a Job from a snapshot of its work with its conversation, which the fork resumes; the Job forked goes on |
| `cflk fork <job> --harness claude\|codex [--on <peer>\|any] [-- <prompt>]` | The same with the other harness: the fork starts afresh, with the prompt (without the conversation) |
| `cflk fork --retry\|--abort <fork>` | Ask again for a fork whose answer was lost (the same Job, never a second), or undo it on its peer: stop and clean it, or drop what a fork that was not made left |
| `cflk pull <job> --finish --abort` | Give up a `finishing` pull, the Job returns to `stopped` |
| `cflk doctor [--fix]` | Check this machine |
| `cflk notify test` | Send a test notice on each channel of `[notify]` |
| `cflk models [--since 7d] [--json]` | The status of Anthropic and OpenAI and, apart, what your organization used (needs an admin key) |
| `cflk models status [--json]` | Only the status, from the public status pages |
| `cflk mcp serve\|token\|install\|uninstall` | The MCP server, see [Use cflk from Claude Code](../mcp/) |
| `cflk tui`, or `cflk` alone in a terminal | The terminal UI over the Jobs of every peer |
| `cflk version` | The version |

## `cflk peers`

Lists the machines tagged `tag:cflk` in `tailscale status --json`, plus those in `peers = [...]` of `~/.config/cflk/config.toml` (`[cflk_path]` says where `cflk` is on a peer, see [Getting started](../getting-started/)). A peer answers if `cflk peer hello` replies over ssh. `cflk ps` and `cflk peers` show an unreachable peer as `unreachable`, in under 5 seconds.

Peers talk only to peers of their own minor version (0.8.x with 0.8.x). A peer of another one shows as `outdated`, with its version and how to update it, and gets no Jobs or orders: `cflk run --on any` skips it and `cflk move` refuses it before stopping the agent. A local build (`dev`) talks to every version.


`QUOTA` is the quota of each harness on that peer. Claude Code and Codex ask `api.anthropic.com` and `chatgpt.com` with the login of the peer itself (the token of `CLAUDE_CODE_OAUTH_TOKEN`, the keychain or `~/.claude/.credentials.json`; the ChatGPT login of `auth.json` of Codex), within 2 seconds; the result is reused for 5 minutes per credential, though simultaneous queries, or a retry after a deadline passed, may ask again. A peer turns this off with `claude_api = false` and `codex_api = false` under `[quota]` in its `~/.config/cflk/config.toml` (absent is on; a value that is not a boolean is a bad configuration and asks nothing). Without it Claude Code is `unsupported`, and Codex comes from the `rate_limits` of its rollouts (the 20 written last, the last MiB of each), as does Codex without a ChatGPT login (also when its credentials are kept only in the keychain, `cli_auth_credentials_store`) or when its API gives no quota (refused, rate-limited, an unknown format or no answer in time). Shown as `codex 71%/7d 42%/5h · hace 3 min`: the fullest window first, a window already reset as `reiniciada`, an observation older than an hour as `vieja hace 3 h`. What a Job brought when it moved from another peer is left out of the rollouts, as it is another account's, so a peer that reads Codex from its rollouts and has not run a turn since says `unknown`. A peer that does not answer has `-`; one whose quota answer is not valid has `unknown` with the reason. The quota belongs to the account, not to the peer, and is the best that can be read, not a guarantee. `cflk doctor` does not ask for quota.

## `cflk peers upgrade`

```sh
cflk peers upgrade --all                 # every peer, this one last, to the version of this cflk
cflk peers upgrade mini --version v0.8.1 # one peer, to a given release
cflk peers upgrade --all --dry-run       # what each one runs and what it would install
```

Each peer downloads the release for its own platform and checks it as `install.sh` does: `ssh-keygen` must verify signatures (OpenSSH 8.2 or newer), `checksums.txt` must be signed by the release key built into `cflk`, and the tarball and the new binary must match before it replaces the old one. A Job that is running keeps running. A `cflk` installed with Homebrew is not touched: use `brew upgrade codeflock` there. `CFLK_RELEASE_BASE_URL` on a peer downloads from a mirror; the signature is checked all the same.

A peer on 0.5 has no upgrade: update it once by hand, with the `install.sh` command `cflk peers` shows for it.

## `cflk run`

Starts a Job on the branch you are on, with your commits including those not pushed. `--on <peer>` picks the machine, `--on any` the one with the fewest Jobs, no `--on` runs it here. `--harness` is `claude` (default) or `codex`. `--branch <b>` starts from that branch or commit instead of the current one. The prompt follows `--`. If a delegation to a peer fails and the error names a Job id, `--on <peer> --id <job>` retries it: the peer answers the Job it already has instead of starting another.

## `cflk attach`

Local: `tmux attach`. Remote: `ssh -t <peer> cflk peer attach <job>`. The id is validated against `^job-[a-z2-7]{10}$` at both ends, and the host comes from the peers `cflk` discovered, never from what you type. `--read-only` watches without sending your keys. Under the bar of tmux, a second line says where you are: `cflk <job> · omarch02 <- mac-mini · claude · waiting`, the peer the Job runs on, the peer it came from when it was moved, its harness and whether the agent is `running` or `waiting` (read every 5 s, so a change shows within 10 s). It is set on that Job's session only, at every attach, and an attach whose line cannot be set goes on without it. Without a terminal on its input, it opens the Job in a new window when it runs in tmux, iTerm2 or Terminal.app, and otherwise prints the command to run.

## `cflk stop` and `cflk resume`

`stop` signals the launch's process group and waits until all of it is gone (30 seconds, then it kills and waits 10 more). If something remains, the Job stays `stopping` until another `cflk stop` clears it. `resume` restarts the agent with its session on the same peer; it is how a `lost` or `stopped` Job comes back. `resume --force` resumes a `moving` Job where it is, and warns that there may be two copies.

## `cflk move`

`cflk move <job> --to <peer>`: stop, commit, send, resume there. Repeating an order with the same transfer id returns its earlier result. If a step after the reservation fails or the peer does not answer, the Job stays `moving` on the origin, without a process:

- `cflk move --retry <job>` repeats the preparation and activation of the same transfer.
- `cflk move --abort <job>` cancels it and the Job returns to `stopped`. If the destination already started it, the abort fails and the Job becomes `moved`. If the destination does not answer, the abort is refused.

A Job with a dirty submodule is not moved. After a move the origin keeps its worktree, which may hold ignored files that did not travel, until `cflk clean <job>`.

## `cflk pull`

`cflk pull <job>` is moving the Job to this peer: it keeps running here. `cflk pull <job> --finish` stops it where it is, brings the exact commit as the branch `cflk/<id>` into the repository of the current directory (it does not change your checkout) and marks the Job `done`. It moves a `cflk/<id>` that is behind the work forward; it refuses if the repo is not the Job's, if `cflk/<id>` here has commits the work lacks, or if another worktree has it checked out. If something fails the Job stays `finishing`: repeat the command, or use `--finish --abort` to return it to `stopped`. `--push` also pushes the branch to the origin; only the code, never the session.

`--pr` pushes and opens the pull request of `cflk/<id>` with `gh` on this machine, or finds the open one: the title is `--title` or the branch, the body names the Job and its sealed commit, never the prompt. `--merge` also merges it once its checks pass (`--auto`, or `--now` without waiting; `--strategy squash|merge|rebase`), only if its head is still the sealed commit. It asks you to type `merge` first, so it only runs on a terminal. Without `gh`, the branch stays pushed, the Job `done`, and the error gives the `gh` command to run.

## `cflk models status`

Reads the public status page of Anthropic (`status.claude.com`) and OpenAI (`status.openai.com`) in parallel, without credentials, and prints one line per provider: `operational`, `degraded`, `outage` or `unknown`, followed by its open incidents (title, state and `https` link) and the components that are not operational. The page indicator decides (`none` is operational, `minor` is degraded, `major` and `critical` are outage); a component that is not operational makes an operational page degraded. A page that does not answer in 5 seconds, answers more than 1 MiB or is not a status page is `unknown`, with a short reason. The command fails (exit 8, `CF_PROVIDER_USAGE_UNAVAILABLE`) only if no provider could be read. It asks only this machine: it does not go through the peers.

## `cflk models`

Shows the status as `cflk models status` does and, in its own section, the usage of your organization that each provider reports for `--since` (`24h`, `7d`, at most `31d`; default `7d`): tokens per model (input without cache, output, cache read, cache write) and cost in USD. Anthropic reports the cost per model and in total; OpenAI only in total, which is not split among models. These are the organization's numbers, not the tokens of your Jobs, and they are never added to them.

The usage needs an organization admin key in the environment: `ANTHROPIC_ADMIN_KEY` (Usage and Cost Analytics API) and `OPENAI_ADMIN_KEY`. A provider without its key is `unsupported (sin admin key)`, never 0; one that fails is `unknown` with the HTTP code and a message of cflk, never the body of the answer. The keys are read only from the environment: cflk does not store them, does not send them to other peers and sends them only to `api.anthropic.com` and `api.openai.com`, without following redirects. They never reach the agents: every harness is launched without them, even if you export them in the shell that starts the Job.

Each source has 5 seconds and one never hides another. `--since` beyond 31 days is refused (`CF_INVALID_REQUEST`): it is the most Anthropic answers per request. The command fails (exit 8) only if no provider's status could be read; with `--json` the error then carries the whole result in `error.details.result`, usage included. Use `--json` for `{"status": ..., "usage": ...}`. MCP offers the status (`models_status`) but not the usage of the organization.

## `cflk stats`

Asks every peer for the summary of the Jobs it has run (the `jobs/` directory plus `history.jsonl`) and groups them here. `--by` groups by `harness`, by `repo` or by `peer` (the peer that owns the Job); without it there is one group. `--since` keeps the Jobs created or launched since then: `30d`, `2w`, `36h` or a date (`2026-11-01`); without it, all there is. `--json` prints the same groups.

Per group: Jobs by state, success, active time (p50 and p95 per Job) and launches per Job.

- **Success** is `done` / (`done` + `failed`); Jobs ended by `pull --finish` are `done`, and `stopped` Jobs count as Jobs but not in the success. A group with fewer than 5 finished Jobs shows `small sample` and no percentage.
- **Active time** is the sum of `exited_at - started_at` of the launches that have both marks. A launch whose agent did not start adds nothing and is counted as `did not start`; one with no end adds nothing and is `running` (the Job runs or waits) or `without an end`.
- A Job that moved counts once, with the state its owner reports and the time of every peer it ran on. If a peer does not answer it is listed as `unreachable`, the other peers are still counted, and a Job that moved shows `partial duration`. A peer with more Jobs than one answer carries (1000) answers the most recent and the totals are marked `partial`.
- A Job from before 0.8 has no creation date: it is dated by the start of its first launch and counted under `approximate date`.

`cflk clean` of a Job that is `done`, `stopped`, `failed` or `lost` appends its summary (one line, at most 4 KiB, mode 0600) to `history.jsonl` in the state directory (`~/.local/state/cflk`, or `CFLK_STATE_DIR`) before deleting anything; if it cannot be written, the clean fails and the Job stays. A clean that is repeated adds another line, and the stats count the Job once. A `moved` Job keeps its record and writes nothing. `history.jsonl` is a summary, not an audit record, and is never rotated. Jobs cleaned before this version are not in it.

## `cflk doctor`

Checks the runtime, `git`, the free disk and, for each harness installed here, its configuration and login, and lists what the Controller and the Worker of 0.4 left on this machine. Each failing check says what to do about it; the command only fails when it cannot run. With `--fix` it stops and removes the Controller and Worker services and the `cf` and `cf.prev` binaries. It never deletes data or credentials: it prints the command. `cflk peers` and `cflk doctor` also ask each peer for a hello; the doctor warns of each peer of another minor version (it waits for them up to 20 s) and says how to update it.

Upgrading from 0.4: see the [retire runbook](https://github.com/Autarquico/codeflock/blob/main/docs/runbooks/retire-controller.md).

## Notices

A peer tells you when one of its Jobs waits for an answer or ends, if its `~/.config/cflk/config.toml` has a `[notify]` table:

```toml
[notify]
ntfy = "https://ntfy.sh/my-topic"    # POST to an ntfy topic
hook = ["/usr/local/bin/my-notice"]  # a program of yours: the notice comes as JSON in its stdin
on   = ["waiting", "done", "failed"] # what notifies; all three by default
preview = false                      # add the last line of the Job's screen
```

There is one notice per turn the agent waits, and one when it ends: `done`, or `failed` with its exit code. Stopping, moving or `pull --finish` are not an end that fails; `pull --finish` sends one `done`. Each channel has 10 seconds and fails on its own; a failure goes to `events.jsonl` of the launch and never holds the Job. The hook runs without a shell and with only `PATH`, `HOME` and `LANG`. The preview has the credentials of the Job removed. Each peer notifies about its own Jobs, so every peer that runs Jobs needs the table. `cflk notify test` sends a test notice on each channel and says which failed.

## `cflk tui`

`cflk tui`, or `cflk` alone in a terminal, opens a terminal UI over the Jobs of every peer: the list on top, the screen of the selected Job below. Keys: `j`/`k` move, `s` sends text to the agent (`enter` sends, `esc` cancels), `a` attaches, `x` stops, `u` resumes, `r` refreshes, `q` quits. It uses the same operations as the commands above.

Two things are read apart from the list and the screen, once a minute, so a peer that answers slowly never delays them.

The quota is a table between the header and the list: one row per peer and harness (Claude Code and Codex), a bar per window with its figure (`5h ████░░░░  36%`), the fullest first, and the age of the observation. Rows from 80 % are in the warning colour, and come first; a quota observed more than an hour ago is dimmed and shows its age (`vieja hace 3 h`), a window already reset shows `reiniciada`, `unsupported` and `?` carry their reason, and a failed read shows `quota ?`. When there are more rows than fit, the last says `+N más`. Below 60 columns or 16 rows there is no table, and the header ends with the fullest quota, as `omarch01 codex 42%`.

Under the title of the selected Job, its usage is a table: one row per model and the total, with input, output, cache read and cache write (`-` where the harness does not say) and a bar with each model's share of the tokens. `no observable (<reason>)` when the session cannot be read (never 0), or `error (<reason>)`; when the table does not fit, only the total. It is asked again when you move to another Job.

## `cflk mcp`

`cflk mcp serve [--profile read|write]` serves the Jobs over MCP on stdin and stdout, or with `--http <addr>` over HTTP to the clients that bear the token of `cflk mcp token` (see [Over HTTP](../mcp/#over-http-from-another-machine)); the profile limits what the model is offered, it is not a security boundary. `cflk mcp install --claude|--codex [--scope user|project] [--profile read|write] [--dry-run]` registers it and writes the skills of cflk (`codeflock`, plus `/handto` and `/workers` for Claude Code); `cflk mcp uninstall` removes them. Codex registers servers for the user only: with `--scope project` only the skill goes to the repository. The tools are listed in [Use cflk from Claude Code](../mcp/).
