#!/usr/bin/env bash
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# record.sh: makes the README recording from a folder of photos. It starts
# Immich, uploads the photos, checks every one on the server, backs the
# stack up with restic, records "refloat rehearse" and writes two GIFs.
#
#   record.sh --photos DIR --lab DIR [--port N] [--out DIR]   everything
#   record.sh --import --photos DIR --lab DIR [--port N]      all but the recording
#   record.sh --film --lab DIR [--port N] [--out DIR]         only the recording
#   record.sh --remove --lab DIR                              delete the lab
#
# PHOTOS holds only photos and is never written to. LAB is a folder of the
# script's own: it receives Immich's data, the restic repository, the
# recorder and the logs, about 2.5 times the size of the photos. When the
# photos on the server are not exactly those in PHOTOS, the Immich data and
# the repository in LAB are made again from nothing. Containers are stopped
# at the end and their data is kept.
#
# Needs Docker, curl, jq, gifsicle, the DejaVu Sans Mono font, and
# "make tools build" at the repository root.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)

ASCIINEMA_URL=https://github.com/asciinema/asciinema/releases/download/v3.2.1/asciinema-x86_64-unknown-linux-musl
ASCIINEMA_SUM=bec9781bc8f297a9d3d74ff60205599507f2abba1183578b8b2f22be4c999214
AGG_URL=https://github.com/asciinema/agg/releases/download/v1.9.0/agg-x86_64-unknown-linux-musl
AGG_SUM=ddcbf6ca044c8ac3a434dcb9ee89fb9e3be87209982b7c2adb55f782e8f0f390
COLS=100
ROWS=30
# Waits longer than WAIT_LIMIT seconds are cut, with a line that says so.
WAIT_LIMIT=4

log() { printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" >&2; }
die() {
	log "ERROR: $*"
	exit 1
}
usage() {
	sed -n 's/^#   \(record.sh.*\)/\1/p' "$0" >&2
	exit 2
}

for cmd in docker curl jq gifsicle; do
	command -v "$cmd" >/dev/null || die "missing command: $cmd"
done
photos='' lab='' port=22830 out=$root/docs/assets mode=all
while [ $# -gt 0 ]; do
	case "$1" in
	--photos | --lab | --port | --out)
		[ $# -ge 2 ] || usage
		printf -v "${1#--}" %s "$2"
		shift 2
		;;
	--import | --film | --remove)
		mode=${1#--}
		shift
		;;
	*) usage ;;
	esac
done
[ -n "$lab" ] || usage
[ "$mode" = film ] || [ "$mode" = remove ] || [ -d "$photos" ] || die "--photos must name a folder"
if [ -d "$lab" ] && [ ! -f "$lab/.recording-lab" ] && [ -n "$(ls -A "$lab")" ]; then
	die "$lab is not empty and was not made by this script"
fi
mkdir -p "$lab/tools" "$lab/logs"
lab=$(cd "$lab" && pwd)
touch "$lab/.recording-lab"
export LAB=$lab PORT=$port
api=http://127.0.0.1:$port/api
helper=docker.io/valkey/valkey:9@sha256:70739f85ad2ee01a726a965584a0f94895f01b0c60b3cc8b0aeef11eaa6888cf

dc() { docker compose -f "$here/compose.yaml" "$@"; }

# as_root ARGS...: runs a command as root in a container that sees LAB as
# /lab; Immich and PostgreSQL write files the calling user cannot remove.
as_root() { docker run --rm --network none -v "$lab:/lab" --entrypoint "$1" "$helper" "${@:2}"; }

wipe_lab() {
	dc down -v >>"$lab/logs/compose.log" 2>&1 || die "docker compose down failed, see $lab/logs/compose.log"
	as_root rm -rf /lab/library /lab/postgres /lab/restic
}

if [ "$mode" = remove ]; then
	wipe_lab
	rm -rf "$lab"
	log "removed $lab"
	exit 0
fi

fetch_tool() { # NAME URL SHA256
	if ! echo "$3  $lab/tools/$1" | sha256sum -c --status 2>/dev/null; then
		curl -fsSL -o "$lab/tools/$1" "$2"
		echo "$3  $lab/tools/$1" | sha256sum -c --quiet || die "checksum of $1 does not match"
	fi
	chmod +x "$lab/tools/$1"
}

start_stack() {
	mkdir -p "$lab/library" "$lab/postgres"
	log "starting Immich on port $port"
	dc up -d >>"$lab/logs/compose.log" 2>&1 || die "docker compose up failed, see $lab/logs/compose.log"
	# Immich exits and is restarted while PostgreSQL makes its first files.
	local waited=0
	until curl -fsS -o /dev/null --max-time 5 "$api/server/ping" 2>/dev/null; do
		[ "$waited" -lt 600 ] || die "Immich did not start, see docker logs photos-immich-server-1"
		sleep 2
		waited=$((waited + 2))
	done
}

login() {
	local who='{"email":"admin@example.com","password":"recordingonly","name":"Admin"}'
	if [ "$(curl -fsS "$api/server/config" | jq -r .isInitialized)" != true ]; then
		curl -fsS -o /dev/null -H 'Content-Type: application/json' -d "$who" "$api/auth/admin-sign-up"
	fi
	TOKEN=$(curl -fsS -H 'Content-Type: application/json' -d "$who" "$api/auth/login" | jq -er .accessToken)
	export TOKEN
}

# digests_match: the sha256 digests of the originals in Immich's upload
# folder, and the sha1 digests in its database, are those of PHOTOS.
digests_match() {
	(cd "$photos" && find . -type f -exec sha256sum {} + | cut -d' ' -f1 | sort) >"$lab/logs/photos.sha256"
	(cd "$photos" && find . -type f -exec sha1sum {} + | cut -d' ' -f1 | sort) >"$lab/logs/photos.sha1"
	[ -s "$lab/logs/photos.sha256" ] || die "no photos in $photos"
	dc exec -T immich-server sh -c 'find /data/upload /data/library -type f ! -name .immich -exec sha256sum {} +' |
		cut -d' ' -f1 | sort >"$lab/logs/server.sha256"
	dc exec -T database psql -U postgres -d immich -Atc \
		"SELECT encode(checksum, 'hex') FROM asset ORDER BY 1" | sort >"$lab/logs/server.sha1"
	cmp -s "$lab/logs/photos.sha256" "$lab/logs/server.sha256" &&
		cmp -s "$lab/logs/photos.sha1" "$lab/logs/server.sha1"
}

upload_one() {
	local when status
	when=$(date -u -r "$1" +%Y-%m-%dT%H:%M:%SZ)
	status=$(curl -fsS -H "Authorization: Bearer $TOKEN" -F "assetData=@\"$1\"" \
		-F "fileCreatedAt=$when" -F "fileModifiedAt=$when" "$API/assets" | jq -r .status)
	[ "$status" = created ] || {
		echo "$1: $status" >&2
		return 1
	}
}

queues_idle() {
	curl -fsS -H "Authorization: Bearer $TOKEN" "$api/jobs" |
		jq -e '[.[].jobCounts | .active + .waiting + .delayed] | add == 0' >/dev/null
}

import() {
	log "uploading $(find "$photos" -type f | wc -l) photos"
	export API=$api
	export -f upload_one
	# shellcheck disable=SC2016 # expanded by the inner shell
	find "$photos" -type f -print0 |
		xargs -0 -P 4 -n 1 bash -c 'upload_one "$1"' _ 2>"$lab/logs/upload.log" ||
		die "an upload failed, see $lab/logs/upload.log"
	log "waiting for thumbnails and metadata"
	until queues_idle && sleep 5 && queues_idle; do sleep 5; done
	digests_match || die "the photos on the server differ from those in $photos, see $lab/logs"
	local count
	count=$(curl -fsS -H "Authorization: Bearer $TOKEN" "$api/assets/statistics" | jq .images)
	[ "$count" = "$(wc -l <"$lab/logs/photos.sha1")" ] || die "Immich counts $count photos"
	log "Immich holds all $count photos, every checksum matches"
}

# backup: Immich's own database dump job, then one restic snapshot of the
# library volume under the path Docker reports for it. The dump is written
# into the library's backups folder.
backup() {
	log "dumping the database and backing up the library"
	dc exec -T immich-server sh -c 'rm -f /data/backups/*.sql.gz*'
	curl -fsS -o /dev/null -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
		-d '{"name":"backup-database"}' "$api/jobs"
	local waited=0
	# shellcheck disable=SC2016 # expanded in the container
	until dc exec -T immich-server sh -c 'test -s "$(ls /data/backups/*.sql.gz)"' 2>/dev/null; do
		[ "$waited" -lt 300 ] || die "Immich wrote no database dump"
		sleep 3
		waited=$((waited + 3))
	done
	as_root rm -rf /lab/restic
	(umask 077 && echo recordingonly >"$lab/restic-password")
	local volume
	volume=$(docker volume inspect -f '{{ .Mountpoint }}' photos_library)
	docker run --rm --network none --hostname old-box -v "$lab:/lab" -v "photos_library:$volume:ro" \
		-v "$(realpath "$root/.tools/restic"):/usr/local/bin/restic:ro" \
		-e RESTIC_REPOSITORY=/lab/restic -e RESTIC_PASSWORD_FILE=/lab/restic-password \
		--entrypoint sh "$helper" -c "restic init && restic backup --no-cache '$volume' && restic check --no-cache && chown -R $(id -u):$(id -g) /lab/restic" \
		>"$lab/logs/backup.log" 2>&1 || die "the backup failed, see $lab/logs/backup.log"
}

# cut_waits: shortens the long waits of an asciicast v3 file and prints how
# long each one was. Every other event keeps its recorded time.
cut_waits() {
	jq -c --argjson limit "$WAIT_LIMIT" '
		if type == "array" and .[1] == "o" and .[0] > $limit then
			[1, "o", "\u001b[7m waited \(.[0] | round) s, cut from this recording \u001b[0m\r\n"],
			[2, "o", .[2]]
		else . end'
}

film() {
	[ -f "$lab/restic/config" ] || die "$lab holds no backup, run without --film first"
	log "recording the rehearsal"
	ln -sf "$root/bin/refloat" "$(realpath "$root/.tools/restic")" "$lab/tools/"
	# With its cache in place, restic does not print the path of a new one.
	HOME=$lab/home XDG_CACHE_HOME='' "$lab/tools/restic" -r "$lab/restic" --password-file "$lab/restic-password" \
		snapshots >"$lab/logs/snapshots.log" 2>&1 || die "restic cannot read the backup, see $lab/logs/snapshots.log"
	local rc=0
	(
		cd "$lab"
		env -i HOME="$lab/home" PATH="$lab/tools:/usr/local/bin:/usr/bin:/bin" TERM=xterm-256color \
			LANG=C.UTF-8 TZ=UTC SHELL=/bin/sh \
			tools/asciinema rec --quiet --headless --overwrite --return --window-size "${COLS}x$ROWS" \
			--command "bash '$here/session.sh'" logs/full.cast
	) || rc=$?
	[ "$rc" = 0 ] || die "the rehearsal did not pass (exit $rc), see $lab/logs/full.cast"
	cut_waits <"$lab/logs/full.cast" >"$lab/logs/short.cast"
	local text
	text=$(jq -r 'select(type == "array") | .[2]' "$lab/logs/full.cast")
	for word in "$(id -un)" "$(uname -n)" "$lab" "$HOME"; do
		! grep -qiF -- "$word" <<<"$text" || die "the recording shows '$word'"
	done
	mkdir -p "$out"
	for theme in light dark; do
		"$lab/tools/agg" --quiet --theme "github-$theme" --font-family 'DejaVu Sans Mono' --font-size 24 \
			--idle-time-limit 60 --last-frame-duration 10 --fps-cap 15 \
			"$lab/logs/short.cast" "$lab/logs/$theme.gif"
		gifsicle -O3 --colors 8 --no-warnings "$lab/logs/$theme.gif" -o "$out/rehearsal-recording-$theme.gif"
	done
	ls -l "$out"/rehearsal-recording-*.gif >&2
}

[ -x "$root/bin/refloat" ] && [ -x "$root/.tools/restic" ] || die "run 'make tools build' in $root first"
fetch_tool asciinema "$ASCIINEMA_URL" "$ASCIINEMA_SUM"
fetch_tool agg "$AGG_URL" "$AGG_SUM"
trap 'dc stop >>"$lab/logs/compose.log" 2>&1' EXIT
if [ -f "$lab/restic/config" ]; then start_stack; fi
if [ "$mode" != film ]; then
	if [ -f "$lab/restic/config" ] && digests_match; then
		log "the lab already holds these photos and a backup of them"
	else
		wipe_lab
		start_stack
		login
		import
		backup
	fi
fi
[ "$mode" = import ] || film
