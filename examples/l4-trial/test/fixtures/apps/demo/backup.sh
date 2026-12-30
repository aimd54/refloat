#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Test fixture: records the call.
printf 'backup %s %s\n' "$1" "$TRIAL_REPO" >>"$FAKE_LOG"
