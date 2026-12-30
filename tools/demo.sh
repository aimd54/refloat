#!/usr/bin/env sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Times the G1 claim: from a fresh Refloat to a first exported runbook,
# driven through the same API calls the wizard makes.
#
# Prereqs: a refloat instance on $REFLOAT_URL that has NOT completed
# first-run setup, the demo lab running, and seed.sh already executed.
#
#   REFLOAT_URL=http://127.0.0.1:8080 \
#   REPO=/absolute/path/examples/demo-lab/repo \
#   REPO_PASSWORD=demo-repo-password \
#   sh tools/demo.sh
set -eu

URL="${REFLOAT_URL:-http://127.0.0.1:8080}"
REPO="${REPO:?set REPO to the demo restic repository path}"
REPO_PASSWORD="${REPO_PASSWORD:-demo-repo-password}"
JAR="$(mktemp)"
trap 'rm -f "$JAR"' EXIT

say() { printf '%s %s\n' "$(date +%T)" "$*"; }
api() { # method path [json]
    m="$1"; p="$2"; body="${3:-}"
    if [ -n "$body" ]; then
        curl -sf -b "$JAR" -c "$JAR" -X "$m" -H 'Content-Type: application/json' -d "$body" "$URL$p"
    else
        curl -sf -b "$JAR" -c "$JAR" -X "$m" "$URL$p"
    fi
}

START=$(date +%s)

say "1/6 first-run setup"
api POST /api/v1/auth/setup '{"username":"demo-admin","password":"demo-admin-password"}' >/dev/null

say "2/6 docker collector"
api POST /api/v1/collect/docker >/dev/null

say "3/6 add restic repository"
api POST /api/v1/repos "{\"kind\":\"restic\",\"uri\":\"$REPO\",\"password\":\"$REPO_PASSWORD\"}" >/dev/null
api POST /api/v1/collect/restic >/dev/null

say "    waiting for inventory + suggestions"
for _ in $(seq 1 30); do
    COUNT=$(api GET /api/v1/services | grep -c '"id"' || true)
    [ "$COUNT" -gt 0 ] && break
    sleep 2
done

say "4/6 confirm suggested mappings"
sleep 3 # let the mapper refresh after the restic run
IDS=$(api GET /api/v1/triage | tr ',' '\n' | sed -n 's/.*"id":"\([0-9a-f]*\)".*/\1/p' | sort -u)
for id in $IDS; do
    api POST "/api/v1/triage/$id" '{"decision":"confirm"}' >/dev/null && say "    confirmed $id"
done
if [ -z "$IDS" ]; then
    # Heuristics found nothing (e.g. the dump path shares no name with a
    # volume): assert the demo mapping manually, as a user would.
    SVC=$(api GET /api/v1/services | tr '{' '\n' | grep '"name":"demo-lab"' | sed -n 's/.*"id":"\([0-9a-f]*\)".*/\1/p' | head -1)
    RID=$(api GET /api/v1/repos | sed -n 's/.*"id":"\([0-9a-f]*\)".*/\1/p' | head -1)
    if [ -n "$SVC" ] && [ -n "$RID" ] && [ -n "${BACKUP_PATH:-}" ]; then
        api POST /api/v1/mappings "{\"service_id\":\"$SVC\",\"repo_id\":\"$RID\",\"path\":\"$BACKUP_PATH\"}" >/dev/null
        say "    asserted manual mapping demo-lab ← $BACKUP_PATH"
    else
        say "    (no suggestions; set BACKUP_PATH to assert a mapping automatically)"
    fi
fi

say "5/6 export the first runbook"
EXPORT=$(api POST /api/v1/runbook/exports)
ID=$(printf '%s' "$EXPORT" | sed -n 's/.*"id":"\([0-9a-f]*\)".*/\1/p')

say "6/6 download runbook.md"
api GET "/api/v1/runbook/exports/$ID/download" > demo-runbook.md
LINES=$(wc -l < demo-runbook.md)

ELAPSED=$(( $(date +%s) - START ))
say "done: runbook ($LINES lines) in ${ELAPSED}s → demo-runbook.md"
say "G1 target is 900s including reading time; the API path took ${ELAPSED}s."
