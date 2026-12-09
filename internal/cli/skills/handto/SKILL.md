---
name: handto
description: Hand the work of this Claude Code session over to another machine of the user through Code Flock, as a new Job that starts from the current branch with a self-contained handoff prompt. Use only when the user types /handto <peer>.
disable-model-invocation: true
argument-hint: <peer|any>
arguments: [peer]
allowed-tools: Bash(cflk peers) Bash(git status --short) Bash(git log --oneline -1) Bash(git branch --show-current) Bash(cflk --json run --on *) Bash(cflk --json run --id *)
---
<!-- cflk-version: {{cflk-version}} -->

# /handto

Hand the work of this session over to the peer `$peer`.

A Claude Code session that cflk did not start cannot move. A handoff therefore means a **new Job** on `$peer` that starts from the current branch. The Job gets the commits, including those not pushed, and a prompt that you write. It does not get this conversation or uncommitted changes.

Peers right now:

!`cflk peers`

Repository state:

!`git branch --show-current`
!`git log --oneline -1`
!`git status --short`

## Steps

1. **Peer.** If `$peer` is empty, or is neither `any` nor a peer above marked `reachable`, say so, show the list and stop. Do not run anything.
2. **Uncommitted changes.** If `git status --short` above lists anything, the Job will not see it. Name the files, tell the user to commit them (or to ask you to commit them) and run `/handto` again. Then stop. Never commit, stash or discard on your own here.
3. **Work in flight.** If this session is waiting on something it alone controls, such as a background agent, a monitor or a pending approval, say what it is and that the Job will not inherit it. If that work would be lost, ask the user before you go on.
4. **Prompt.** Write the handoff prompt. It must stand alone, because the agent knows nothing of this conversation. Use these sections:
   - **Objective:** what is being built and what done means.
   - **State:** what is done and verified, and what is written but untested, with commits, PRs and issues by number.
   - **Next steps:** an ordered list. The first item must be executable without thinking: the file, the function and the acceptance criterion.
   - **Decisions:** each decision with its reason, including the options discarded.
   - **Traps:** what took effort to discover.
   - **How to verify:** exact commands and the expected numbers.
   - **Rules:** the user's constraints that apply, such as language, approvals, what not to touch, and where to push.

   Name files by repository path, not by local absolute paths of this machine. Never include secrets, tokens or credentials.

   Also state at the top of the prompt where the work lives. The Job works on branch `cflk/<id>`, created from `<current branch>` at `<commit>`. If the work must end up on `<current branch>`, say how: push to it, or leave it on `cflk/<id>` for the user to bring back.

   The agent of a Job may run with its permissions pre-approved, so nothing stops it at a step the user approves in person, such as a merge, a deploy or a deletion. For each such step, write in the prompt that the agent must stop, ask the user and wait for an explicit yes.
5. **Run.** Run this once (`$peer` may be `any`). The prompt goes in a quoted heredoc, never inside plain quotes: there the shell would run any backtick or `$(...)` in it on this machine. No line of the prompt may be exactly `CFLK_HANDOFF`.

   ```
   cflk --json run --on $peer -- "$(cat <<'CFLK_HANDOFF'
   <prompt>
   CFLK_HANDOFF
   )"
   ```

6. **Success.** Show the user:
   - the Job id, the peer and the branch `cflk/<id>`;
   - `cflk attach <job>`, to enter it;
   - `cflk pull <job> --finish`, to bring its branch back here when it is done.

   Then tell them to close this session with `/exit`. Do not keep working here: the Job now has the work.
7. **Failure.** Show the `code` and the `message` as printed, except a token, a key or a password in a URL, which you replace with `***`.
   - If the message says the Job may be running or exists, do not run again: give the user the `cflk show <job>` it names.
   - If it ends in `retry with: cflk run --id <job> --on <peer> ...`, run that once, as `cflk --json run --id <job> --on <peer> ...`, with the same prompt in the same heredoc. It names the peer even when you asked for `any`, which `--id` does not take.
   - Otherwise stop. Do not change the arguments or add other flags.
