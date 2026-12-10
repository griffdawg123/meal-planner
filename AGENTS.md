# Agent Instructions

## Repository remote and credentials

The Amp project is connected directly to GitHub. `origin` must point to `https://github.com/griffdawg123/meal-planner`, and all pushes go there. The Amp-hosted mirror is retired: if a local checkout still has an `orb` remote from `dev/orb setup`, stop using it or remove it with `git remote remove orb`.

Never add GitHub tokens, SSH keys, or other credentials to repository files. In an orb, use the GitHub access the orb already provides instead of configuring new credentials.

If `origin` points somewhere else or the topology is ambiguous, do not push; explain what was found and ask the user. Do not rename, replace, or add remotes without the user's request. Never force-push.

## Orb development workflow

Orbs may commit, push feature branches to GitHub, and open pull requests.

- Start from an up-to-date `origin/main` and create a task branch before committing.
- Implement and verify the requested change, then commit it on the task branch.
- Push the task branch to `origin` and open a pull request when the user asks for the work to be published.
- Use one Git worktree, or one orb, per concurrent task.

### Legacy mirror tooling

`dev/orb`, `dev/backends/amp`, and `docs/orb-workflow.md` were built for the retired Amp-hosted mirror, as was the credential boundary that `docs/devloop-workflow.md` describes (orbs never touch GitHub; only the local checkout pushes). They are deprecated: do not use them for direct-GitHub orb work, and follow this file where they disagree with it.

## Sending development tasks to an orb

A local agent may delegate a well-scoped development task to a new orb when the user requests remote execution or when isolated, asynchronous execution is useful. Keep small local edits and tasks that depend on uncommitted local state in the current checkout.

Before delegation:

1. Push any local state the task depends on to a GitHub branch. The orb starts from GitHub and does not receive uncommitted or unpushed local files.
2. Write a complete task prompt containing the outcome, relevant context, scope, constraints, required verification, and the branch to start from. The orb does not inherit the local conversation.
3. Preserve the returned thread URL. Use that thread for follow-up rather than starting a replacement task.

The local agent remains responsible for the outcome. After the orb finishes, fetch its branch or pull request, inspect every changed file, run the appropriate combined checks, and resolve issues locally or send follow-up instructions to the same orb thread. Do not merge merely because the orb reports success.

## Returning local edits to an existing orb

When the user wants local follow-up edits sent back to an existing orb, commit them and push the task branch to GitHub, then ask the orb to integrate that branch:

1. In the orb, first inspect the working tree and current branch. Do not overwrite uncommitted or divergent work.
2. Fetch the task branch from `origin`.
3. Integrate it with a fast-forward-only merge when possible, then continue work and verification.

```bash
# Local checkout
git push origin HEAD:task/<name>

# Amp orb checkout
git fetch origin task/<name>
git merge --ff-only origin/task/<name>
```

If fast-forward integration is impossible, stop and report the divergence rather than rebasing, resetting, force-pushing, or guessing which side should win.

## Claiming GitHub issues

Parallel workers and agent swarms coordinate through the `in-progress` label so two of them do not work the same issue.

1. Before starting implementation on an issue, check whether it is already claimed: it has the `in-progress` label or an open pull request references it. If it is claimed, do not duplicate the work; pick another issue or report the conflict.

   ```bash
   gh issue view <number> --json labels,state
   gh pr list --state open --search "<number> in:body"
   ```

2. Claim the issue by adding the `in-progress` label before making any changes. Create the label first if the repository does not have it.

   ```bash
   gh label create in-progress --color FBCA04 --description "Claimed by a worker" 2>/dev/null || true
   gh issue edit <number> --add-label in-progress
   ```

3. Release the claim by removing the label if you stop without opening a pull request, and once the work lands.

   ```bash
   gh issue edit <number> --remove-label in-progress
   ```

## Branching and pull requests

Do not commit or push directly to `main`. All work, local or in an orb, lands on a dedicated feature/task branch cut from `origin/main`, never on `main` itself.

- Create the branch first: `git switch -c <branch>` from an up-to-date `origin/main`.
- Push the branch with `git push -u origin <branch>`.
- Open a pull request for the branch with `gh pr create`, referencing the GitHub issue(s) it addresses.
- Merge only on the user's explicit approval — same bar as publishing itself. Do not self-merge because CI or review looks clean.

  The one exception is `dev/devloop` (see `docs/devloop-workflow.md`), which
  may merge a PR without per-PR human approval — but only when it ran the
  full gate itself: an independent reviewer backend passed and required CI
  checks are green. This does not extend to any other agent or orb work,
  which still needs explicit human approval to merge, and it does not permit
  `dev/devloop` to skip, weaken, or bypass its own gate.

`main` is intended to be protected on GitHub (require a pull request before merging; no force pushes or deletions). If a required action to configure or verify that protection is denied by the local permission system, stop, explain what was attempted and why, and let the user configure it or grant the permission — do not look for a workaround.

## Publishing

Publish only via a feature branch and pull request (see above), never a direct push to `main`. Publishing requires the user's explicit request.

Before the first push of a branch, rebase it onto the latest `origin/main`. Once a branch is pushed, never rebase it, since that would need a force-push; to pick up newer `main` changes, merge `origin/main` into the branch instead.

After rebasing or merging, and before every push, run the same gate as CI (`.github/workflows/test.yml`) and push only when all three pass:

```bash
gofmt -l .                  # must print nothing
go vet ./...
CGO_ENABLED=0 go test ./...
```
