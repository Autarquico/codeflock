---
title: Use cflk from Claude Code or Codex
description: Register the cflk MCP server in Claude Code or Codex, choose a profile, and drive Jobs from the model.
---

Code Flock home: [autarquico.github.io/codeflock](https://autarquico.github.io/codeflock/).

`cflk mcp serve` is an MCP server that lets Claude Code or Codex use the peer network from inside their own session: see the Jobs of every machine, start one, read its screen, answer it, enter it, move it, bring it back. The model gets a fixed set of tools, each the same as a `cflk` command. It has no shell. You normally do not run the server yourself; the tool starts it.

## Install

```sh
cflk mcp install --claude
cflk mcp install --codex
```

Each command registers the server with the CLI of that tool (`claude mcp add`, `codex mcp add`), so `claude` or `codex` must be on your `PATH`; if it is not, the command fails before writing anything. It also writes the skills of cflk. The `codeflock` skill tells the model when to use Code Flock and how. For Claude Code there are also two slash commands: `/workers` lists the peers and their Jobs, with the commands to enter, resume or bring back each one, and `/handto <peer|any>` hands the work of the session over to another machine as a new Job, with a handoff prompt that the model writes. The Job starts from the current branch and its commits, without the conversation or uncommitted changes. Codex gets only `codeflock`. Running it again replaces the registration and leaves a current skill alone. A skill with the same name that cflk did not write stops the install before anything changes, and the `/handto` and `/workers` of cflk 0.4 are replaced.

| Flag | Meaning |
| --- | --- |
| `--claude`, `--codex` | Which tool to set up. |
| `--scope user\|project` | `user` (default): this machine. `project`: this repository; `.claude`, `.claude/skills` and `.agents/skills` must not be links, and uninstall removes them if they are left empty. |
| `--profile read\|write` | What the model may do. |
| `--dry-run` | Print what would run and what would be written, and change nothing. |

Claude Code and Codex load MCP servers and skills when a session starts: open a new session after an install, or after changing `--profile`. The skills are embedded in the `cflk` binary; after updating `cflk`, run `cflk mcp install` again to refresh them. For Codex, the command also sets `tool_timeout_sec` of the server in `$CODEX_HOME/config.toml`, because Codex cuts a tool call at 60 seconds and moving a Job can take longer; a value that is already there is kept. It also sets `approval_mode = "approve"` for each tool that only looks (`[mcp_servers.cflk.tools.<tool>]`: `jobs_list`, `jobs_get`, `peers_list` and the rest of the read tools), because inside a Codex Job nobody can answer Codex when it asks, and without it those calls are refused. The tools that change something (`jobs_run`, `jobs_eval`, `jobs_send`, `jobs_move` and the rest) and `jobs_attach` keep the default of Codex, which is to ask; in a Job that means they are not available, since `jobs_eval` runs any command on any peer and `jobs_run` starts agents. To let Codex call one of them without asking, at your own risk, add its table yourself, for example `[mcp_servers.cflk.tools.jobs_run]` with `approval_mode = "approve"`. A table of a tool that you wrote stays, also when you run install again, and a value of `tool_timeout_sec` that cflk cannot read is left as it is.

## Uninstall

```sh
cflk mcp uninstall --claude
cflk mcp uninstall --codex
```

It removes the registration and each `SKILL.md` it wrote, and the directory of each only if it is then empty. Other skills are not touched.

## Tools

On the wire the tools are named with an underscore.

| Tool | Command | In `read` |
| --- | --- | --- |
| `peers_list` | `cflk peers` | yes |
| `peers_quota` | the `QUOTA` column of `cflk peers`, as `{peers: [{name, reachable, quota}]}` | yes |
| `jobs_list` | `cflk ps` | yes |
| `jobs_stats` | `cflk stats --by --since` | yes |
| `jobs_get` | `cflk show` | yes |
| `jobs_screen` | `cflk screen` | yes |
| `jobs_transcript` | `cflk transcript`, one page per call with `after` | yes, without text |
| `jobs_attach` | `cflk attach` | yes, always read-only |
| `models_status` | `cflk models status` | yes |
| `jobs_run` | `cflk run` | no |
| `jobs_send` | `cflk send` | no |
| `jobs_stop`, `jobs_resume` | `cflk stop`, `cflk resume` | no |
| `jobs_clean` | `cflk clean` | no |
| `jobs_move` | `cflk move --to`, `--retry`, `--abort` | no |
| `jobs_diff` | `cflk diff`, the patch cut to 64 KiB | yes |
| `jobs_eval_get` | `cflk eval --show` | yes |
| `jobs_eval` | `cflk eval`, without waiting | no |
| `jobs_fork` | `cflk fork`, with `retry`, `abort` | no |
| `jobs_pull` | `cflk pull`, with `--finish`, `--push`, `--pr`, `--abort` (merging is only on a terminal) | no |

In the `read` profile the tools that change something do not exist. `jobs_attach` opens the Job in a new window of the terminal the server runs in (tmux, iTerm2 or Terminal.app) and, with `read`, always read-only, even if the model asks otherwise. If no window can be opened, it fails with the command to run by hand.

A typical turn: the model calls `jobs_list`, sees a Job `waiting`, reads `jobs_screen` to see what the agent asks, answers with `jobs_send`, and later `jobs_pull` to bring the work here.

## Limits

- **Profiles are a local restriction on the model, not a security boundary.** They apply to `cflk mcp serve` on your machine. They do not limit the peers: every peer trusts every other one fully, and anyone who can run commands as you can just use `cflk`.
- **There is no shell.** The server only runs the `cflk` operations above.
- **`write` lets the model send input to agents**, which run with their permission prompts off. Choose `read` if you want the model to watch only.
- **`jobs_transcript` shows text only with `write` over stdio.** In `read`, and in any profile over HTTP, entries carry roles, tool names, outcomes, times and counts, never what was said or read. Today the server only speaks stdio.
- **`read` already shows the screen of Jobs** through `jobs_screen`. Do not give it to a model that should not see what your Jobs print.

## What is tested, and what is not

The install and uninstall commands are tested in CI with fake `claude` and `codex` programs. They have not been run against every version of the real tools. On real machines, `cflk mcp serve` was checked to list its tools and the Jobs of the peers, and `cflk mcp install --claude` to register it in Claude Code, which then listed the peers and started a Job on another one. A registration left by 0.4 (`mcp serve --profile execute`) is not replaced: remove it first with `claude mcp remove --scope user cflk`. The other peer tools call the same code as the CLI commands of the same name; what of that was checked by hand is in [Getting started](../getting-started/). `jobs_attach` was not.

## Running the server by hand

```sh
cflk mcp serve --profile read
```

Standard output carries only the MCP protocol and diagnostics go to standard error, so do not pipe it through anything else. `--json` is rejected.

## Over HTTP, from another machine

A client that cannot start `cflk` itself, or that runs on another machine of the tailnet, can reach a peer's server over HTTP:

```sh
# on the peer that serves
cflk mcp serve --http 100.101.102.103:7391          # its address in the tailnet; profile read unless --profile write
cflk mcp token                                       # where the token is (~/.config/cflk/mcp-token)

# where the client runs
export CFLK_MCP_TOKEN="$(ssh peer cat .config/cflk/mcp-token)"
cflk mcp install --claude --http http://peer:7391/   # or --codex
```

- Every request needs `Authorization: Bearer <token>`; a request from a browser (with an `Origin` header) is refused. The token is created on the first `serve --http`, only its owner can read it, and `cflk mcp token --rotate` replaces it: clients with the old one are refused from the next request.
- The server listens only on loopback or on the tailnet (100.64.0.0/10, fd7a:115c:a1e0::/48). Any other address needs `--any-address`, and then only the token protects it. There is no TLS: the tailnet encrypts, and outside it put a proxy in front.
- Over HTTP the profile is `read` unless told, and `jobs_attach` does not exist: it would open a window on the server's machine.
- `install --http` never writes the token. Claude Code gets the header `Authorization: Bearer ${CFLK_MCP_TOKEN}`, which it expands when it connects, and Codex `--bearer-token-env-var CFLK_MCP_TOKEN`. Both need `CFLK_MCP_TOKEN` in their environment. `uninstall --http <url>` removes only a registration of that URL.
- The server writes one line per call to standard error: the tool, its result code and how long it took, never its arguments.
- It runs in the foreground until Ctrl-C. To keep it running, use a user service of your own, such as a systemd unit with `ExecStart=/usr/local/bin/cflk mcp serve --http 100.101.102.103:7391`.

### On macOS with the firewall on

The application firewall turns away connections to a binary it has no rule for. The server starts and prints its address, but a client gets `Empty reply from server`, `ECONNRESET` or no answer at all. `cflk doctor` (component `firewall`) and `cflk mcp serve --http` itself warn when this is the case. Add the rule on the Mac that serves, with the path of the binary as it is (`~/.local/bin/cflk` expanded):

```sh
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --remove ~/.local/bin/cflk
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add ~/.local/bin/cflk --unblockapp ~/.local/bin/cflk
```

Repeat both after every update or reinstall. The installer and `cflk upgrade` sign `cflk` for this Mac only (ad hoc), and a rule holds only for the binary it was added for: after an update, `socketfilterfw --listapps` still shows the old rule as `Allow incoming connections`, but it lets nothing in, and `--add` alone does not renew it. The warning finds this out by connecting to itself outside loopback. Checked on a Mac mini (Intel, macOS 15.8) with 0.8.0-beta.3.

Checked with Claude Code 2.1.341 and Codex 0.175.0 (`go test -tags realcli -run RealHTTP ./cmd/cflk`).
