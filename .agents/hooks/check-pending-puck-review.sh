#!/usr/bin/env bash
set -euo pipefail

# Stop hook: if a PR was created during this turn and we have not already
# triggered a continuation, instruct the agent to run the puck-pr-review skill
# before stopping.

exec python3 -c '
import json
import os
import sys

try:
    payload = json.load(sys.stdin)
except Exception:
    print("{}")
    sys.exit(0)

if payload.get("continuationActive"):
    print("{}")
    sys.exit(0)

if payload.get("terminationReason") != "NO_TOOL_CALL":
    print("{}")
    sys.exit(0)

artifact_dir = payload.get("artifactDirectoryPath") or ""
conv_id = payload.get("conversationId") or "default"
if not artifact_dir:
    print("{}")
    sys.exit(0)

marker = os.path.join(artifact_dir, "scratch", f".pending_puck_review_{conv_id}")
if not os.path.exists(marker):
    print("{}")
    sys.exit(0)

try:
    os.remove(marker)
except OSError:
    pass

print(json.dumps({
    "decision": "continue",
    "reason": (
        "A pull request was just created in this turn. Follow the puck-pr-review skill "
        "(.agents/skills/puck-pr-review/SKILL.md): hand the PR to Puck via the amp-puck MCP "
        "server for an independent review, address any requested changes, verify GitHub Actions "
        "CI checks are green, and merge once approved (unless AGENTS.md or .agents/hooks.json "
        "was modified, or Puck MCP is not connected in this session—in which case report the PR "
        "URL to the user)."
    ),
}))
'
