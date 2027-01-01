# Probe specs: teaching Refloat your apps

A probe spec tells Refloat what a specific application looks like and
how to prove a restore of it actually worked. Without one, L4 falls back
to generic checks of each container: its healthcheck, else its exposed
ports. They are weaker evidence, and the result of the drill says so
([What a pass rests on](drills.md#what-a-pass-rests-on)).

Specs ship embedded (`probes/` in the repo) and can be overridden or
extended by dropping YAML files into `<data>/probes/`: a file with the
same `metadata.name` replaces the built-in one.

## Format (`probes.refloat.io/v1alpha1`)

The real, complete shape: taken from the shipped Immich spec:

```yaml
apiVersion: probes.refloat.io/v1alpha1
kind: AppProbe
metadata:
  name: immich
match:
  images:
    - "ghcr.io/immich-app/immich-server*"   # glob; tag/digest ignored
  compose_service_hints:                    # fallback match on service name
    - immich-server
    - immich
requires: [postgres, redis]                 # inferred DEPENDS_ON edges (0.6)
volumes:
  - role: media-library                     # role hint for mapping heuristics
    mount_hints:
      - /usr/src/app/upload
restore:
  order: [postgres, redis, immich-server]   # L4 (v0.2) start order
  ready:
    http:
      path: /api/server/ping
      expect_status: 200
      timeout: 120s
checks:
  - name: assets-present
    sql:
      engine: postgres                      # v0.1 executes postgres only
      query: "SELECT count(*) FROM asset"
      expect: "> 0"
  - name: api-alive                         # http checks run in L4 (v0.2)
    http:
      path: /api/server/ping
      expect_status: 200
success: all                                # all | any (default all)
```

Field notes:

- **match.images**: glob against the observed image reference with
  tag/digest stripped; `compose_service_hints` catches renamed or
  mirrored images.
- **http checks** go to the lowest TCP port that the container exposes or
  publishes, else to the one its image exposes. When there is none, the
  drill fails before it restores anything: declare the port under
  `expose:` in the compose file and recreate the container. On the host
  network, or in the network of another container, only the ports of the
  image count.
- **requires**: names matched against sibling containers to draw
  dependency edges when compose `depends_on` is absent.
- **checks[].sql**: executed during **L3** against the restored
  sandbox database. `expect` accepts `> N`, `>= N`, or an exact number.
  Checks run against every restored non-template database; a check
  passes if any database satisfies it (schemas move between DBs across
  app versions).
- **success: any**: one passing check suffices; use it for apps whose
  schema varies widely across versions.
- SQLite-backed apps (e.g. Vaultwarden's default) get no SQL checks in
  v0.1: their spec still contributes matching, `requires`, and volume
  roles.

## Licence

Probe specs are under [Apache-2.0](../probes/LICENSE), while the rest of
Refloat is under the AGPL ([LICENSING.md](../LICENSING.md)). Anyone may
reuse them, in any tool. A spec you contribute comes under Apache-2.0
with a DCO sign-off (`git commit -s`). Start the file with:

```yaml
# Copyright The Refloat Authors
# SPDX-License-Identifier: Apache-2.0
```

## Contributing a spec

1. Copy a shipped spec (`probes/paperless-ngx.yaml` is a good template).
2. Verify the ready endpoint against the upstream image as currently
   shipped, not just the docs.
3. Pick SQL checks that prove **data survived**, not merely that the
   app boots: count the main content table, confirm the migrations
   table exists.
4. Drop the file in `<data>/probes/`, run an L3 drill, and confirm your
   checks appear in the run transcript.
5. PR it into `probes/` noting which upstream version you verified
   against.

Naming: file and `metadata.name` should match the app's common
self-hosted name (the compose service name people actually use).
