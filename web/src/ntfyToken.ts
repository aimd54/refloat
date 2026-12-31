// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// The ntfy access token belongs to one server. The API deletes it when the
// scheme, host or port of the server URL changes.

function origin(address: string): string {
  try {
    const { protocol, host } = new URL(address);
    return `${protocol}//${host}`;
  } catch {
    return address;
  }
}

/** What a blank token field does, given the saved URL and the typed one. */
export function tokenHint(savedURL: string, typedURL: string): string {
  if (savedURL !== "" && savedURL !== typedURL && origin(savedURL) !== origin(typedURL)) {
    return "the server changes: type its token here, the saved one will be deleted";
  }
  return "optional; stored encrypted; blank keeps the current one";
}

/** Shown after a save that deleted the token and brought no other. */
export const tokenDeletedNote =
  "The saved access token was for the previous server and is deleted. If the new server needs one, type it above and save.";
