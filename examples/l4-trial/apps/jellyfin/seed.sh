#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: completes Jellyfin's startup wizard (admin user) and adds one
# library over the media dir, through the REST API
# (https://api.jellyfin.org). Idempotent: the wizard runs only while
# /System/Info/Public reports it incomplete, and the library is added
# only when it is missing.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT
client='MediaBrowser Client="refloat-trial", Device="seed", DeviceId="refloat-trial-seed", Version="1.0"'

wait_http "$base/health" 300
if [ "$(curl -fsS "$base/System/Info/Public" | jq -r .StartupWizardCompleted)" != true ]; then
	curl -fsS -o /dev/null -H 'Content-Type: application/json' \
		-d '{"UICulture":"en-US","MetadataCountryCode":"US","PreferredMetadataLanguage":"en"}' \
		"$base/Startup/Configuration"
	# GET creates the first user; POST names it and sets its password.
	curl -fsS -o /dev/null "$base/Startup/User"
	jq -n --arg n "$ADMIN_USERNAME" --arg p "$ADMIN_PASSWORD" '{Name: $n, Password: $p}' |
		curl -fsS -o /dev/null -H 'Content-Type: application/json' -d @- "$base/Startup/User"
	curl -fsS -o /dev/null -X POST "$base/Startup/Complete"
fi
token=$(jq -n --arg n "$ADMIN_USERNAME" --arg p "$ADMIN_PASSWORD" '{Username: $n, Pw: $p}' |
	curl -fsS -H 'Content-Type: application/json' -H "Authorization: $client" -d @- \
		"$base/Users/AuthenticateByName" | jq -r .AccessToken)
auth="Authorization: MediaBrowser Token=\"$token\""
if ! curl -fsS -H "$auth" "$base/Library/VirtualFolders" | jq -e '.[] | select(.Name == "Trial media")' >/dev/null; then
	curl -fsS -o /dev/null -X POST -H "$auth" -H 'Content-Type: application/json' -d '{"LibraryOptions":{}}' \
		"$base/Library/VirtualFolders?name=Trial%20media&collectionType=homevideos&paths=%2Fmedia&refreshLibrary=true"
fi
log "jellyfin: admin user and library 'Trial media' present"
