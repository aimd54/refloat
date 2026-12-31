#!/usr/bin/env bash
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# session.sh: what the recording shows. record.sh runs it in the lab folder.
# Each command is typed out, then run; its output is not touched.
set -euo pipefail

run() {
	local i
	printf '\033[1m$\033[0m '
	sleep 0.6
	for ((i = 0; i < ${#1}; i++)); do
		printf '%s' "${1:i:1}"
		sleep 0.035
	done
	sleep 0.5
	printf '\n'
	eval "$1"
}

run 'export RESTIC_REPOSITORY=restic RESTIC_PASSWORD_FILE=restic-password'
run 'restic snapshots --compact'
sleep 2
run 'refloat rehearse --project photos > report.txt'
sleep 2
run 'head -n 14 report.txt'
sleep 3.5
run 'tail -n +16 report.txt'
