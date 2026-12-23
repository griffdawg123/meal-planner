#!/usr/bin/env bash
set -euo pipefail

# PostToolUse hook for run_command: records a local marker when `gh pr create`
# succeeds so the Stop hook can remind the agent to hand the PR to Puck for
# independent review before ending the turn.

exec python3 -c '
import json
import os
import re
import sys

try:
    payload = json.load(sys.stdin)
except Exception:
    print("{}")
    sys.exit(0)

if payload.get("error"):
    print("{}")
    sys.exit(0)

args = (payload.get("toolCall") or {}).get("args") or {}
cmd = args.get("CommandLine") or ""
if not re.search(r"(^|[;&|\s/])gh\s+pr\s+create(\s|$)", cmd):
    print("{}")
    sys.exit(0)

artifact_dir = payload.get("artifactDirectoryPath") or ""
conv_id = payload.get("conversationId") or "default"
if artifact_dir:
    scratch = os.path.join(artifact_dir, "scratch")
    os.makedirs(scratch, exist_ok=True)
    marker = os.path.join(scratch, f".pending_puck_review_{conv_id}")
    with open(marker, "w", encoding="utf-8") as f:
        f.write(cmd + "\n")

print("{}")
'
