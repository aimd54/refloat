#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Static checks of the ten apps/<app> dirs: the files exist, app.env
# lists only known backup styles, backup.sh handles each of them,
# compose.yaml cites its official source and pins every image, and every
# script parses. When the docker compose plugin is installed, every
# compose.yaml must also pass "docker compose config -q" (no daemon
# needed); without it those checks are skipped.
set -u
TRIAL_ROOT=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=test/helpers.sh
. "$TRIAL_ROOT/test/helpers.sh"
APPS_ALL=$(sed -n 's/^APPS_ALL="\(.*\)"$/\1/p' "$TRIAL_ROOT/run-trial.sh")
TRIAL_DATA=/srv/rf-trial
export TRIAL_DATA

yes_no() { if "$@"; then echo yes; else echo no; fi; }

check "run-trial.sh lists ten apps" 10 "$(echo "$APPS_ALL" | wc -w | tr -d ' ')"
check "apps/ holds exactly those apps" "$(echo "$APPS_ALL" | tr ' ' '\n' | sort)" \
	"$(for d in "$TRIAL_ROOT"/apps/*/; do basename "$d"; done | sort)"

have_compose=no
if docker compose version >/dev/null 2>&1; then have_compose=yes; fi

for app in $APPS_ALL; do
	d=$TRIAL_ROOT/apps/$app
	for f in compose.yaml app.env seed.sh backup.sh; do
		check "$app: $f exists" yes "$(yes_no test -f "$d/$f")"
	done
	styles=$(sh -c '. "$1" && printf "%s" "$STYLES"' _ "$d/app.env" 2>/dev/null)
	check "$app: app.env lists styles" yes "$(yes_no test -n "$styles")"
	for s in $styles; do
		check "$app: style $s is dump or live" yes "$(case $s in dump | live) echo yes ;; *) echo no ;; esac)"
		check "$app: backup.sh handles $s" yes "$(yes_no grep -Eq "^[[:space:]]*$s\)" "$d/backup.sh")"
	done
	check "$app: compose.yaml cites its official source" yes \
		"$(yes_no grep -Eqs '^# Source: https://' "$d/compose.yaml")"
	check "$app: every image has a pinned tag" "" "$(awk '
		/^[[:space:]]*image:/ {
			ref = $2; gsub(/["'\'']/, "", ref); sub(/@sha256:.*/, "", ref)
			n = split(ref, part, "/")
			if (index(ref, "$") || index(part[n], ":") == 0 || part[n] ~ /:latest$/) print ref
		}' "$d/compose.yaml" 2>/dev/null)"
	# "down -v" removes what the project owns: a fixed name would reach
	# a volume or network outside trial-<app>.
	check "$app: volumes and networks keep the project prefix" no \
		"$(yes_no grep -Eqs '^([[:space:]]+)?(name|external):' "$d/compose.yaml")"
	check "$app: host paths stay under TRIAL_DATA" "" "$(awk '
		/^[[:space:]]*(- |source: )["'\'']?[$.~\/]/ && !/\$\{TRIAL_DATA:-\/srv\/rf-trial\}\// && !/\/etc\/localtime:/ && !/\$\{TRIAL_PORT\}/ { print }
	' "$d/compose.yaml" 2>/dev/null)"
	check "$app: ports are published on 127.0.0.1 only" "" "$(awk '
		/\$\{TRIAL_PORT\}/ && !/127\.0\.0\.1:\$\{TRIAL_PORT\}:/ { print }
	' "$d/compose.yaml" 2>/dev/null)"
	for f in "$d"/*.sh; do
		check "$app: $(basename "$f") parses" "" "$(sh -n "$f" 2>&1)"
	done
	if [ "$have_compose" = yes ]; then
		check "$app: docker compose config -q" "" \
			"$(docker compose -p "trial-$app" -f "$d/compose.yaml" --env-file "$d/app.env" config -q 2>&1)"
	fi
done
if [ "$have_compose" = no ]; then
	printf '# skipped: docker compose config (no compose plugin)\n'
fi
finish
