#!/bin/sh
# Copyright The Refloat Authors
# SPDX-License-Identifier: AGPL-3.0-only
#
# Test fixture: records the call; FAKE_SEED_FAIL=demo makes it fail.
printf 'seed %s %s\n' "$PROJECT" "$TRIAL_REPO" >>"$FAKE_LOG"
[ "${FAKE_SEED_FAIL:-}" != demo ]
