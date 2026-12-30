// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// The backup tools Refloat reads, as the repository forms present them.

export type RepoKind = "restic" | "borg" | "kopia";

export interface RepoKindInfo {
  kind: RepoKind;
  label: string;
  placeholder: string;
  hint: string;
  passwordRequired: boolean;
}

export const repoKinds: RepoKindInfo[] = [
  {
    kind: "restic",
    label: "restic",
    placeholder: "/backups/repo or s3:… or rest:…",
    hint: "Any repository URI restic accepts.",
    passwordRequired: true,
  },
  {
    kind: "borg",
    label: "borg",
    placeholder: "/backups/borg or ssh://user@host/./repo",
    hint: "A local path or ssh:// URL. Leave the passphrase empty for an unencrypted repository.",
    passwordRequired: false,
  },
  {
    kind: "kopia",
    label: "kopia",
    placeholder: "/backups/kopia or s3:endpoint/bucket/prefix",
    hint: "A path, filesystem:<path>, s3:<endpoint>/<bucket>[/<prefix>], b2:<bucket>[/<prefix>] or rclone:<remote>:<path>.",
    passwordRequired: true,
  },
];

export function repoKind(kind: string): RepoKindInfo {
  return repoKinds.find((k) => k.kind === kind) ?? repoKinds[0];
}
