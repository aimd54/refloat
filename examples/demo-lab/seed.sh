#!/usr/bin/env sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Seeds the demo lab: content in the database, a first dump, and a
# local restic repository with real snapshots of the dump volume.
# Requires: docker compose (the lab up), restic (or ../../.tools/restic).
set -eu

cd "$(dirname "$0")"

RESTIC="${RESTIC:-}"
if [ -z "$RESTIC" ]; then
    if command -v restic >/dev/null 2>&1; then RESTIC=restic;
    elif [ -x ../../.tools/restic ]; then RESTIC=../../.tools/restic;
    else echo "restic not found; run 'make tools' at the repo root or install restic" >&2; exit 1; fi
fi

export RESTIC_REPOSITORY="${RESTIC_REPOSITORY:-$(pwd)/repo}"
export RESTIC_PASSWORD="${RESTIC_PASSWORD:-demo-repo-password}"

echo "==> waiting for postgres"
for _ in $(seq 1 30); do
    docker compose exec -T demo-db pg_isready -U demo -d demoapp >/dev/null 2>&1 && break
    sleep 1
done

echo "==> seeding demo data"
docker compose exec -T demo-db psql -U demo -d demoapp >/dev/null << 'SQL'
CREATE TABLE IF NOT EXISTS album (id serial PRIMARY KEY, title text NOT NULL, created_at timestamptz DEFAULT now());
CREATE TABLE IF NOT EXISTS photo (id serial PRIMARY KEY, album_id int REFERENCES album(id), filename text NOT NULL, taken_at timestamptz DEFAULT now());
INSERT INTO album (title)
SELECT 'album-' || g FROM generate_series(1, 5) g
ON CONFLICT DO NOTHING;
INSERT INTO photo (album_id, filename)
SELECT (g % 5) + 1, 'img-' || g || '.jpg' FROM generate_series(1, 200) g
ON CONFLICT DO NOTHING;
SQL

echo "==> writing web content"
docker compose exec -T -u root demo-web sh -c \
    'echo "<h1>demo-lab</h1><p>If you can read this after a restore drill, the runbook told the truth.</p>" > /usr/share/nginx/html/index.html' \
    2>/dev/null || echo "   (web content step skipped: volume is ro in this compose)"

echo "==> forcing a fresh dump"
docker compose exec -T demo-dumper sh -c \
    'PGPASSWORD=demo-not-a-real-secret pg_dump -h demo-db -U demo -d demoapp -F c -f /dumps/demoapp-seed.dump'

echo "==> creating restic repo at $RESTIC_REPOSITORY"
$RESTIC snapshots >/dev/null 2>&1 || $RESTIC init

echo "==> snapshotting the dump volume"
# Copy the dumps out through a container (works with rootless and
# remote docker alike) into a stable path, so re-running seed.sh grows
# the same snapshot lineage and path-based mapping stays deterministic.
EXPORT_DIR="$(pwd)/dumps-export"
mkdir -p "$EXPORT_DIR"
docker run --rm -v demo-lab_demo_dumps:/dumps:ro -v "$EXPORT_DIR":/out alpine:3 \
    sh -c 'cp /dumps/*.dump /out/ 2>/dev/null || true'
$RESTIC backup "$EXPORT_DIR" --tag demo-dumps

$RESTIC snapshots --compact
cat << EOF

Demo lab ready.
  repo:          $RESTIC_REPOSITORY
  password:      $RESTIC_PASSWORD
  backed-up path: $EXPORT_DIR

In Refloat: add this repository (Settings or wizard step 2), run the
collectors, confirm the demo-db ↔ dumps mapping in Triage, and schedule
an L3 drill: it will restore the newest demoapp dump into a sandbox
and verify the album/photo tables survived.
EOF
