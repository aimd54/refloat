#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# seed.sh: installs WordPress through its installer form, then publishes
# one post through XML-RPC (wp.newPost, enabled by default:
# https://developer.wordpress.org/apis/xml-rpc/). Idempotent: the
# installer is skipped when WordPress reports "Already Installed", and the
# post is created only when a search for it finds nothing.
# shellcheck disable=SC2153,SC2154 # app.env (sourced by app_load) sets the variables
set -eu
TRIAL_ROOT=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source=lib.sh
. "$TRIAL_ROOT/lib.sh"
app_load "$(dirname "$0")"
base=http://127.0.0.1:$TRIAL_PORT

# REST without pretty permalinks: ?rest_route= works on a fresh install.
posts() { curl -fsS "$base/?rest_route=/wp/v2/posts&search=refloat-trial" | jq length; }

# install.php answers 200 once PHP reaches the database.
retry 300 curl -fsS -o /dev/null "$base/wp-admin/install.php"
if ! curl -fsS "$base/wp-admin/install.php" | grep -qi 'already installed'; then
	curl -fsS -o /dev/null \
		--data-urlencode "weblog_title=Refloat trial" \
		--data-urlencode "user_name=$ADMIN_USERNAME" \
		--data-urlencode "admin_password=$ADMIN_PASSWORD" \
		--data-urlencode "admin_password2=$ADMIN_PASSWORD" \
		--data-urlencode "admin_email=$ADMIN_EMAIL" \
		--data-urlencode "blog_public=0" \
		"$base/wp-admin/install.php?step=2"
fi
if [ "$(posts)" = 0 ]; then
	xml=$(printf '<?xml version="1.0"?><methodCall><methodName>wp.newPost</methodName><params>%s%s%s%s</params></methodCall>' \
		'<param><value><int>1</int></value></param>' \
		"<param><value><string>$ADMIN_USERNAME</string></value></param>" \
		"<param><value><string>$ADMIN_PASSWORD</string></value></param>" \
		'<param><value><struct><member><name>post_title</name><value><string>refloat-trial</string></value></member><member><name>post_content</name><value><string>Seeded by the Refloat L4 trial.</string></value></member><member><name>post_status</name><value><string>publish</string></value></member></struct></value></param>')
	resp=$(curl -fsS -H 'Content-Type: text/xml' --data-binary "$xml" "$base/xmlrpc.php")
	case "$resp" in
	*faultCode*) die "wordpress: wp.newPost failed: $resp" ;;
	esac
fi
[ "$(posts)" = 1 ] || die "wordpress: the post refloat-trial is not visible"
log "wordpress: post refloat-trial published"
