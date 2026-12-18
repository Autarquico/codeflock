# Code Flock

Code Flock (`cflk`) keeps your coding agents (Claude Code, Codex) working on another machine of your own network while you use this one for something else. You can enter them to see what they do, answer them, move them to another machine, and bring the work back. All from Claude Code.

It is a network of equal peers over [Tailscale](https://tailscale.com), ssh, tmux and git. There is no Controller and no daemon: every machine with `cflk` can launch a Job, hand it to another, receive one, and see the Jobs of all.

Landing page: <https://autarquico.github.io/codeflock/>

## Status

Pre-release. The latest is `v0.8.0-beta.2`: the peer network with fleet upkeep (`cflk peers upgrade`, `outdated` peers), notifications, MCP over HTTP, experiments (`fork`, `diff`, `eval`, `pull --finish --pr|--merge`) and visibility (tokens, quota, `models`, `transcript`, `stats`). Peers only talk to peers of the same minor. `v0.4.0-beta.8` is the last release with a Controller, and 0.5 and later cannot read its state.

Checked by hand on four machines (two Macs and two Linux boxes, [runbook](docs/runbooks/release.md)): an upgrade of the whole network with `cflk peers upgrade`; Claude Code and Codex Jobs moved between peers and back, remembering the conversation; notifications; MCP over HTTP; fork, diff, eval and `pull --finish --pr|--merge`; tokens, quota, `models status`, `transcript --follow` and `stats`. Not yet checked by hand: the `tui`, `attach`, `/handto` and `/workers`, an expired login, `models` with an admin key, Homebrew, and `mcp serve --http` on a Mac with the application firewall on.

## Install

On every machine of the network:

```bash
curl -fsSL https://github.com/Autarquico/codeflock/releases/download/v0.8.0-beta.2/install.sh | CFLK_VERSION=v0.8.0-beta.2 sh
```

`releases/latest` skips prereleases: pin the version, as above, while 0.8.0 is a beta. A machine needs `git`, `tmux` and at least one harness (`claude`, `codex`). Then follow the [getting started guide](docs/guide/getting-started.md).

## Commands

| CLI | MCP tool | What it does |
| --- | --- | --- |
| `cflk peers` | `peers_list` | Peers, whether they answer, their harnesses and number of Jobs |
| `cflk ps [--peer p]` | `jobs_list` | Jobs of all peers (or one) |
| `cflk show <job>` | `jobs_get` | One Job |
| `cflk run [--on p\|any] [--harness h] -- "prompt"` | `jobs_run` | Start a Job on the current branch |
| `cflk screen <job>` | `jobs_screen` | What its terminal shows now |
| `cflk send <job> "text"` | `jobs_send` | Type into the agent |
| `cflk attach <job> [--read-only]` | `jobs_attach` | Enter it, local or remote |
| `cflk stop <job>` / `cflk resume <job>` | `jobs_stop` / `jobs_resume` | Stop / resume on the same peer |
| `cflk clean <job> [--force]` | `jobs_clean` | Delete what a `moved` or `done` Job left on this peer (refuses work nothing else holds; `--force` deletes it, CLI only) |
| `cflk move <job> --to p` | `jobs_move` | Move it and resume it on another peer |
| `cflk pull <job> [--finish [--push]]` | `jobs_pull` | Bring it to this peer |
| `cflk tui` (or `cflk` alone in a terminal) | - | Terminal UI over the Jobs of every peer |
| `cflk doctor [--fix]` | - | Check this machine; `--fix` removes what 0.4 left |

Details in the [CLI reference](docs/guide/cli.md).

## Configuration

Peers without the Tailscale tag `tag:cflk` go in `~/.config/cflk/config.toml`:

```toml
peers = ["mac-mini.local", "omarch01"]

[cflk_path]
"mac-mini.local" = "bin/cflk"   # only if cflk is not in ~/.local/bin there
```

See [Getting started](docs/guide/getting-started.md).

## From Claude Code

```bash
cflk mcp install --claude
```

registers the MCP server and the skills of cflk, so Claude Code can use the commands above as tools and gets the `/workers` and `/handto` slash commands. See [Use cflk from Claude Code](docs/guide/mcp.md).

## What is not there any more

The Controller, Projects, Workflows, Environments, the scheduler and centrally stored secrets are gone from 0.5.0. Each machine keeps its own Claude and Codex login and its own git credentials. Upgrading from 0.4: run `cflk doctor --fix` on each machine, and see [the retire runbook](docs/runbooks/retire-controller.md) for what to stop and delete.

## Documentation

- Guide: [`docs/guide/`](docs/guide/)
- Specification of the peer network: [`docs/specs/p2p-peers.md`](docs/specs/p2p-peers.md)
- Architecture decisions: [`docs/adr/`](docs/adr/)

## Build

Requires Go (see `go.mod`) and, for integration tests, `git` and `tmux`.

```bash
make build          # bin/cflk, static, no cgo
make test           # unit tests
make lint           # golangci-lint v2, including layering rules
make cross          # linux/amd64, linux/arm64, darwin/amd64, darwin/arm64
```

```bash
./bin/cflk version
```

## License

[Apache-2.0](LICENSE)
