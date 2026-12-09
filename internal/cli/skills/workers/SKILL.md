---
name: workers
description: List the Code Flock peers (the user's machines) and the Jobs on them, and say how to enter, answer or bring back each one. Use only when the user types /workers.
disable-model-invocation: true
allowed-tools: Bash(cflk peers) Bash(cflk ps)
---
<!-- cflk-version: {{cflk-version}} -->

# /workers

Peers, with whether they answer, their harnesses and how many Jobs they hold. Only a `reachable` peer can take work with `/handto <peer>`:

!`cflk peers`

Jobs on every peer that answered:

!`cflk ps`

## Steps

1. **Peers.** Show them as they are, so that an `unreachable` one is plain to see. The Jobs of an unreachable peer are missing from the list below, but that does not mean they are gone. Say so whenever a peer is unreachable.
2. **Live Jobs.** Under the peers, list the live Jobs, each with its PEER, STATE, HARNESS, REPO and BRANCH. A Job is live in every state except `moved`, `done` and `failed`.
   - Put `waiting` first: the agent is asking something and needs an answer.
   - If there are no live Jobs, say so.
3. **Records.** Group the `moved`, `done` and `failed` Jobs in one short line. A `moved` Job is only the record left on the old peer: the live copy appears under its new peer.
4. **Commands for each live Job.** Give the exact commands for the user to run in another terminal:
   - `cflk attach <job>` to enter it (`--read-only` to watch without typing).
   - `cflk pull <job> --finish` to stop it and bring its branch `cflk/<id>` here.
   - For `stopped` or `lost`: `cflk resume <job>`.
   - For `moving`: `cflk move --retry <job>` or `cflk move --abort <job>`.

   Never run any of these yourself. `attach` takes over a terminal, and the others change the Job.
5. **Errors.** If a command above failed, show its `CF_*` code and message exactly as printed. Do not run anything else.
