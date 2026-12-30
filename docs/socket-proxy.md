# Docker socket proxy setup

Refloat never needs the raw Docker socket. Give it a filtered HTTP
proxy instead; the proxy, not Refloat, enforces what is reachable.

## Observation plane (required)

GET-only. This is the preset in `deploy/compose.yaml`:

```yaml
services:
  socket-proxy:
    image: lscr.io/linuxserver/socket-proxy:latest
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

## Drill plane (optional, opt-in)

The drill runner builds disposable sandboxes, so it needs POST and
exec. Run a **second** proxy for it (`--profile drill` in the reference
compose):

```yaml
  drill-proxy:
    image: lscr.io/linuxserver/socket-proxy:latest
    environment:
      - CONTAINERS=1
      - IMAGES=1
      - NETWORKS=1
      - VOLUMES=1
      - POST=1         # create/start/remove: scoped by refloat's rails
      - EXEC=1         # probes run inside the sandbox
      - INFO=1
      - VERSION=1
      - PING=1
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs: [/run]
```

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

On the remote host, run the same write-capable `drill-proxy` and expose
it to the Refloat host (over your LAN, ideally behind TLS or a
Wireguard/SSH tunnel: a write-capable Docker endpoint is root-equivalent
on that box):

```yaml
# On the drill-box, e.g. docker-compose.drill.yml
services:
  drill-proxy:
    image: lscr.io/linuxserver/socket-proxy:latest
    environment:
      - CONTAINERS=1
      - IMAGES=1
      - NETWORKS=1
      - VOLUMES=1
      - POST=1
      - EXEC=1
      - INFO=1
      - VERSION=1
      - PING=1
    ports:
      - "192.0.2.50:2375:2375"   # bind to the LAN iface the Refloat host uses
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
    read_only: true
    tmpfs: [/run]
```

Then add the profile under **Settings** (settings key `drill.runners`):

```json
{ "profiles": [ { "name": "drill-box", "docker_host": "tcp://192.0.2.50:2375" } ] }
```

`192.0.2.50` is a documentation-only address (RFC 5737); use the
drill-box's real LAN address in both places.

The runner now appears in the Drill Center's "Schedule a drill" form.
The default local runner keeps using the `drill.runner` `docker_host`.

**One requirement worth stating plainly:** restic still runs on the
Refloat host and streams restores to the remote engine over the Docker
API, so **the backup repository must be reachable from the Refloat host**
(not only from the drill-box). For a repository that only the second box
can reach, an in-sandbox restic worker is planned as a follow-up: see
the drill-plane note in [security-two-plane.md](security-two-plane.md).

`ssh://` addresses are not supported. To avoid exposing a TCP port, forward
the remote socket with SSH and give `docker_host` the local end, as
[rehearse.md](rehearse.md) shows.
