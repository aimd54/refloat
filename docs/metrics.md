# Prometheus metrics

Refloat can expose a Prometheus text-exposition endpoint at `/metrics` so a
scraper can trend restore readiness over time and alert on it: an RPO that
crept past policy, a drill that started failing, a collector that went quiet.

It is **off by default**. Enable it in **Settings → Metrics (Prometheus)**
(or `PUT /api/v1/settings/metrics.enabled` with `true`). While disabled the
endpoint returns `404`.

## Exposure model

`/metrics` sits **outside the login session**: scrapers don't carry the
`refloat_session` cookie, so cookie auth doesn't fit. Two controls guard it
instead:

1. **Bind to a trusted network.** Refloat listens on every interface by
   default. Set `REFLOAT_LISTEN=127.0.0.1:8080`, or publish the container's
   port on localhost only, and let the reverse proxy that fronts the UI
   scope `/metrics` to a private monitoring network.
2. **Optional scrape token.** Set one in Settings; it is stored encrypted
   with the age key like every other credential. When a token is set, a
   scrape must send `Authorization: Bearer <token>` or it gets `401`.

## Scrape config

```yaml
scrape_configs:
  - job_name: refloat
    metrics_path: /metrics
    static_configs:
      - targets: ["127.0.0.1:8080"]
    # only if a scrape token is configured:
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/refloat.token
```

## Metrics

| Metric | Type | Labels | Meaning |
|--------|------|--------|---------|
| `refloat_build_info` | gauge | `version`, `commit` | Always 1; carries build metadata. |
| `refloat_lab_score` | gauge | none | Lab-wide restore-confidence score (0–100). |
| `refloat_services_total` | gauge | none | Number of synthesized services. |
| `refloat_restore_confidence` | gauge | `service` | Per-service restore-confidence score (0–100). |
| `refloat_rpo_seconds` | gauge | `service` | Age of the newest backup covering a service, in seconds (only when a mapping is confirmed and a covering snapshot exists). |
| `refloat_rpo_policy_seconds` | gauge | `service` | The per-service RPO policy threshold, in seconds. |
| `refloat_rpo_breach` | gauge | `service` | 1 when the measured RPO breaches policy, else 0. |
| `refloat_drill_last_success_timestamp` | gauge | `service`, `level` | Unix time of the last passing drill per service and level. |
| `refloat_drill_runs_total` | counter | `status`, `failure_kind` | Drill runs grouped by outcome; `failure_kind` is empty for non-failures. |
| `refloat_collector_up` | gauge | `collector` | 1 when the collector's last run succeeded. |
| `refloat_collector_last_run_timestamp` | gauge | `collector` | Unix time of the collector's last run. |
| `refloat_collector_last_duration_seconds` | gauge | `collector` | Duration of the collector's last run. |
| `refloat_collector_entities` / `refloat_collector_edges` | gauge | `collector` | Entities / edges upserted on the last run. |

### Example alerts

```yaml
groups:
  - name: refloat
    rules:
      - alert: RefloatRPOBreach
        expr: refloat_rpo_breach > 0
        for: 1h
        annotations:
          summary: "{{ $labels.service }} backup is older than its RPO policy"
      - alert: RefloatDrillStale
        # no L2+ drill has passed for a gold service in 30 days
        expr: time() - max by (service) (refloat_drill_last_success_timestamp) > 30 * 86400
        annotations:
          summary: "{{ $labels.service }} has not passed a restore drill in 30 days"
```

The exposition is produced by a small built-in encoder (no client library),
so Refloat stays a single dependency-light static binary; the output is the
standard text format every scraper understands.
