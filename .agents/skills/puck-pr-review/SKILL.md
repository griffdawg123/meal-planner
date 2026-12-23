---
name: puck-pr-review
description: >-
  Hand a newly opened pull request to Puck via the amp-puck MCP server for
  independent code review, address any requested changes, verify GitHub Actions
  CI checks are green, and merge once approved. Use right after opening a PR
  when autonomous review and merge is desired.
---

# Puck Independent PR Review & Merge Workflow

Use this workflow after pushing a feature branch and opening a pull request with
`gh pr create`. It enforces the independent-review auto-merge gate in
`AGENTS.md`.

## Prerequisites

- The `amp-puck` MCP server (`https://ampcode.com/mcp`) must be connected and
  authenticated in the current session (e.g. via `agy` or `~/.gemini/config/mcp_config.json`).
- If Puck MCP tools are **not** available in the current session, do **not**
  self-merge: report the PR URL to the user and stop for human review.

## Steps

1. **Confirm the PR URL and head SHA on GitHub**:
   ```bash
   gh pr view <number> -R griffdawg123/meal-planner --json number,url,headRefOid,files
   ```
   Check the changed `files` list: if the PR modifies `AGENTS.md` or
   `.agents/hooks.json`, **do not auto-merge** (you may still ask Puck to review
   it, but leave final merge to human approval).

2. **Request an independent review from Puck via MCP**:
   Send Puck:
   - The PR URL and exact `headRefOid`
   - The addressed GitHub issue number(s) and acceptance criteria
   - Instructions to review the PR diff independently for correctness, edge
     cases, household data isolation/security, test coverage, and `AGENTS.md`
     compliance, and return a clear verdict:
     - `APPROVE` (no blocking findings), or
     - `REQUEST_CHANGES` (concrete, actionable findings).

3. **Handle review feedback (up to 2 fix rounds)**:
   - If Puck returns `REQUEST_CHANGES`:
     1. Fix every blocking finding on the same feature branch.
     2. Re-run the full local CI gate:
        ```bash
        gofmt -l .
        go vet ./...
        CGO_ENABLED=0 go test ./...
        ```
     3. Commit and push a follow-up commit to the existing PR branch (never
        rebase or force-push after the first push).
     4. Re-check `headRefOid` and ask Puck to re-review the updated PR.
   - If Puck still requests changes after 2 fix rounds, stop and escalate to the
     user with Puck's findings.

4. **Verify GitHub Actions CI checks are green**:
   ```bash
   gh pr checks <number> -R griffdawg123/meal-planner
   ```
   Wait until all required checks pass on the latest `headRefOid`. If any check
   fails, inspect the failed logs, fix, push, and re-verify both CI and Puck's
   review.

5. **Merge and clean up**:
   Only once **both** Puck explicitly approved the current `headRefOid` **and**
   CI is green (and neither `AGENTS.md` nor `.agents/hooks.json` was modified):
   ```bash
   gh pr merge <number> -R griffdawg123/meal-planner --squash --delete-branch
   gh issue edit <issue-number> -R griffdawg123/meal-planner --remove-label in-progress
   ```
   Then fast-forward local `main`:
   ```bash
   git switch main && git pull --ff-only origin main
   ```
