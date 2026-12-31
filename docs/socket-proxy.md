# Docker socket proxy setup

Refloat never needs the raw Docker socket. Give it a filtered HTTP
proxy instead; the proxy, not Refloat, enforces what is reachable.

## Observation plane (required)

GET-only. This is the preset in `deploy/compose.yaml`:

```yaml
services:
  socket-proxy:
    image: lscr.io/linuxserver/socket-proxy:3.4.11@sha256:82cd81286ce9b7378d33ed21163fab119dbd36682d165a9e6eff4355ab5fde59
    environment:
      - CONTAINERS=1   # list/inspect containers
      - IMAGES=1       # image digests for pinning
      - NETWORKS=1
      - VOLUMES=1
      - INFO=1         # host facts for the runbook
      - VERSION=1
      - PING=1
      - EVENTS=1
      - POST=0         # ← the point: no mutating verb passes
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs: [/run]
```

Point Refloat at it with `DOCKER_HOST=tcp://socket-proxy:2375`.

`tecnativa/docker-socket-proxy` works identically (same env-var
contract) if you prefer it.

The image is pinned to a release and its digest, because a new release can
refuse calls that the one before allowed. To update it, change the tag and
the digest together in your compose file, then run an L4 drill.
`docker buildx imagetools inspect <image>:<tag>` prints the digest.

## Drill plane (optional, opt-in)

The drill runner builds disposable sandboxes, so it needs POST and
exec. Run a **second** proxy for it (`--profile drill` in the reference
compose):

```yaml
  drill-proxy:
    image: lscr.io/linuxserver/socket-proxy:3.4.11@sha256:82cd81286ce9b7378d33ed21163fab119dbd36682d165a9e6eff4355ab5fde59
    environment:
      - CONTAINERS=1
      - IMAGES=1
      - NETWORKS=1
      - VOLUMES=1
      - POST=1         # create/start/remove: scoped by refloat's rails
      - EXEC=1         # probes run inside the sandbox
      - ALLOW_ARCHIVE=1  # restored files are copied into the sandbox
      - ALLOW_LOGS=1   # the checks read the sandbox's logs
      - INFO=1
      - VERSION=1
      - PING=1
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs: [/run]
```

Recent `linuxserver/socket-proxy` images refuse the archive and logs
calls unless `ALLOW_ARCHIVE` and `ALLOW_LOGS` are set; older ones ignore
both. A drill that lacks a permission names the call that the proxy
refused, for example `refuses the call POST /networks/create`.

| Refused | What the drill does |
|---|---|
| `POST` | L3 and L4 fail with `start_failure` at `create sandbox network` |
| `ALLOW_ARCHIVE` | L4 fails with `restore_error` at the first restored folder |
| `EXEC` | L4 fails with `restore_error` once a folder is restored |
| `ALLOW_LOGS` | L4 can still pass, but the transcript says `not checked` at `check:db-roles`, and failures lack the containers' last log lines |

Then tell Refloat to use it, in one of two ways:

- **As a named runner.** Under **Settings**, "Drill runners (remote
  engines)", add a runner with the Docker host
  `tcp://drill-proxy:2375`, and pick it in the Drill Center when you
  schedule a drill.
- **As the default (`local`) runner**, used by every drill that names no
  other. The interface has no field for it; write the `drill.runner`
  setting through the API:

  ```bash
  read -r REFLOAT_USER; read -rs REFLOAT_PASS
  jq -n --arg u "$REFLOAT_USER" --arg p "$REFLOAT_PASS" \
    '{username: $u, password: $p}' |
    curl -fsS -c refloat.cookies -H 'Content-Type: application/json' \
      -d @- http://localhost:8080/api/v1/auth/login
  curl -fsS -b refloat.cookies -X PUT -H 'Content-Type: application/json' \
    -d '{"docker_host": "tcp://drill-proxy:2375"}' \
    http://localhost:8080/api/v1/settings/drill.runner
  rm refloat.cookies
  ```

Using the same socket for both planes works and is supported, but you
lose the upstream enforcement for observation: you are then trusting
Refloat's in-code rails alone. The two-proxy split is the documented
default for a reason.

## Remote or dedicated drill hosts

Running drills on an expendable second machine keeps restored data and
resource spikes off your production host entirely. Refloat models this
with **named runner profiles**: each drill picks which engine builds its
sandbox (default: the local runner above).

On the remote host, run the same write-capable `drill-proxy`. A
write-capable Docker endpoint is root-equivalent on that box, and `tcp://`
is neither encrypted nor authenticated, so publish it on the loopback
address only and reach it through an SSH tunnel:

```yaml
# On the drill-box, e.g. docker-compose.drill.yml
services:
  drill-proxy:
    image: lscr.io/linuxserver/socket-proxy:3.4.11@sha256:82cd81286ce9b7378d33ed21163fab119dbd36682d165a9e6eff4355ab5fde59
    environment:
      - CONTAINERS=1
      - IMAGES=1
      - NETWORKS=1
      - VOLUMES=1
      - POST=1
      - EXEC=1
      - ALLOW_ARCHIVE=1
      - ALLOW_LOGS=1
      - INFO=1
      - VERSION=1
      - PING=1
    ports:
      - "127.0.0.1:2375:2375"
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs: [/run]
```

On the Refloat host, the tunnel has to listen where the Refloat container
can reach it: `127.0.0.1` inside the container is the container itself.
Use the host's address on the `default` network of the compose project,
never `0.0.0.0` or a LAN address:

```bash
docker network inspect refloat_default \
  --format '{{(index .IPAM.Config 0).Gateway}}'   # for example 172.25.0.1
ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
  -L 172.25.0.1:12375:127.0.0.1:2375 admin@drill-box
```

Every container on the Refloat host can reach that address, so all of
them get the drill-box's Docker engine. Keep the tunnel running as a
service: Refloat does not open it. If the network is created again, check
the address. A firewall on the Refloat host may need a rule that lets the
container network reach the port.

Then add the runner in **Settings**, under "Drill runners (remote
engines)": the name `drill-box` and the Docker host
`tcp://172.25.0.1:12375`. The same through the API is the settings key
`drill.runners`:

```json
{ "profiles": [ { "name": "drill-box", "docker_host": "tcp://172.25.0.1:12375" } ] }
```

A Docker host is `tcp://host:port` or `unix:///path/to/docker.sock`,
without a user or a password: Docker would not send them. Names are unique,
and `local` is the default runner's. An invalid runner is not saved.

Over WireGuard, or on a trusted, isolated segment, the proxy can listen on
the drill-box's address there instead (`"192.0.2.50:2375:2375"`, a
documentation address), with `tcp://192.0.2.50:2375` as the Docker host.
Without WireGuard, restored data then crosses the segment in clear.

The runner now appears in the Drill Center's "Schedule a drill" form, for
manual and scheduled runs. The default local runner keeps using the
`drill.runner` `docker_host`.

### Checking a runner

Settings checks a runner when you add it, and again with the button beside
it. A runner that is off is saved all the same. The check shows the
version and the architecture of the engine, or which of these it met:

- the address cannot be reached, does not answer within 8 seconds, or
  closes the connection, as a tunnel does when nothing runs at its far end;
- the port expects TLS or is an SSH server;
- the proxy refuses calls that a drill needs, with the settings to turn on;
- the proxy answers but its engine does not, or no Docker engine is there.

It creates nothing on the engine: every call names an object that does not
exist. So it does not test creating containers, networks and volumes,
copying files, or pulling images. Press **Run now** on a drill for that.

The backup tool still runs on the Refloat host and streams restores to
the remote engine over the Docker API, so
**the backup repository must be reachable from the Refloat host**
(not only from the drill-box). For a repository that only the second box
can reach, an in-sandbox restic worker is planned as a follow-up: see
the drill-plane note in [security-two-plane.md](security-two-plane.md).

### What crosses the network

- **Restored data**, uncompressed: every mapped folder and the database
  dump go from the Refloat host to the drill-box. An L4 with 200 MiB of
  files sent 210 MB and received under 1 MB.
- **Not the images.** The drill-box pulls the ones it lacks from their
  registry, by digest and without a login. Pull an image from a private
  registry on the drill-box beforehand. An image without a digest, such as
  one built on the Refloat host, is never sent either: load it on the
  drill-box under the same tag, or the drill fails with `start_failure`
  and "no digest observed", and names the runner whose engine lacks the
  image.

### When the drill-box cannot be reached

The drill fails with `start_failure`, `connection to runner "drill-box"
failed` and the address it tried. If the connection breaks while a drill
runs, that drill fails and its sandbox stays on the drill-box, with the
restored data, until the drill runs again or
[the orphan collection](drills.md#interrupted-drills) removes it.

`ssh://` addresses are not supported. The form with a forwarded Unix
socket in [rehearse.md](rehearse.md) suits a `refloat` that runs outside a
container.
