---
name: local-uat
description: >-
  Run local browser-based UAT against the Meal Planner web UI, verify flows and
  SQLite persistence across reloads, and file discovered bugs or UX pickups as
  GitHub issues. Use when the user asks to run UAT, test the app locally in a
  browser, or verify a feature branch end to end.
---

# Meal Planner Local UAT Runbook

Use this procedure to test the Meal Planner web UI end to end without modifying
the repository's working tree or `./meal-planner.db`.

## Prerequisites

- Keep all UAT artifacts (binary, SQLite DB) in the conversation scratch
  directory (`<Artifact Directory Path>/scratch/`).
- Leave SMTP and Telegram env vars unset so magic-link sign-in URLs are logged
  directly to stderr.

## Steps

1. **Build the static binary into scratch** (sandboxed):
   ```bash
   mkdir -p <scratch>
   rm -f <scratch>/uat.db <scratch>/uat.db-journal
   CGO_ENABLED=0 go build -o <scratch>/meal-planner ./cmd/meal-planner
   ```

2. **Start the local web server as a background daemon**:
   ```bash
   <scratch>/meal-planner -db <scratch>/uat.db -web-addr 127.0.0.1:8123
   ```
   Confirm the daemon task log reports `web chat UI listening on http://127.0.0.1:8123`.

3. **Phase 1 — Register via the browser subagent**:
   - Launch the `browser` subagent (`Model: "flash"`) against `http://127.0.0.1:8123`.
   - Have it verify the sign-in view, switch to **Create household**, submit a test
     household (e.g. `UAT Household`, `Alex`, `alex@example.com`,
     `Australia/Melbourne`), verify feedback + form reset, and pause with the tab open.

4. **Capture the magic link & run Phase 2 in the same tab**:
   - Read the daemon task log to extract the `web: magic link for ...` URL.
   - Send the URL to the same browser subagent via `send_message` to sign in and
     verify the target flows (e.g. onboarding, `plan week`, shopping list
     commands, `confirm plan`, Model panel save/test, Members panel).
   - **Always include a full page reload** (`http://127.0.0.1:8123/`) after
     mutating actions to verify SQLite persistence, message ordering, and panel
     state.
   - **Check GPU usage for local LLM tests**: When testing against a local model
     provider (e.g. `llama-server` on `localhost:8080`), run `nvidia-smi` before
     and during inference to confirm VRAM allocation and GPU utilization.

5. **Clean up & file pickups**:
   - Stop the local server daemon via `manage_task` (`kill`). Leave the browser
     subagent idle.
   - File **all** discovered bugs and UX pickups as GitHub issues (`gh issue create`)
     with reproduction steps and root-cause pointers before starting fixes, so
     smaller bugs can be deferred or delegated while focusing on high-priority MVP
     gaps.
