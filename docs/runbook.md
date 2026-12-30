# The recovery runbook

The runbook is Refloat's core artifact: a self-contained recovery document
built from the live graph, ordered for a stressed human, where every restore
procedure carries the verification stamp of the last drill that proved it. It
assumes the machine that generated it is among the casualties, so it is
designed to live on a shelf, not only in the app.

Generate one from **Runbook Studio** (or `POST /api/v1/runbook/exports`).
Each export is a small directory containing three files:

| File | What it is | Endpoint |
|------|-----------|----------|
| `runbook.html` | Print-ready, self-contained HTML: **open this to print or save as PDF** | `/api/v1/runbook/exports/{id}/html` (served inline) |
| `runbook.md` | The same content as Markdown, for reading and version control | `/api/v1/runbook/exports/{id}/download` |
| `graph.json` | The machine-readable entity graph, so the runbook's claims can be re-derived without Refloat | `/api/v1/runbook/exports/{id}/graph` |

A password written into a repository's address
(`rest:https://user:password@host/`) appears as `[REDACTED]` in all three
files. Keep it in your password manager: a restore needs it, and the
runbook does not hold it. An export keeps the text it was made with, so
one that shows such a password has to be deleted from `<data>/exports`.

## Print / PDF

Refloat does **not** bundle a headless browser: it can't live in a
distroless image, and shelling out to one would be a heavy, fragile
dependency. Instead the HTML export carries an embedded print stylesheet, and
"PDF" is your browser's own **Print → Save as PDF**:

1. In Runbook Studio, click **print / PDF** on an export (opens `runbook.html`
   in a new tab).
2. Print the page (`Ctrl/Cmd + P`) and choose **Save as PDF**.

The **emergency card** (what the system is, where the passwords live, where
the data and backups physically are) is laid out to print as its own first
page, so the single most important sheet stands alone.

## Structure

1. **Emergency card**: read-this-first facts observation can't know (set them
   in Settings → Emergency card facts).
2. **Hardware & network**: hosts, networks, published endpoints.
3. **Boot order**: dependency-sorted layers; start each only after the
   previous is healthy.
4. **Services**: per service, containers with digest-pinned images, backup
   location and measured RPO, verification stamps ("last worked on …, took …"),
   and the concrete restore procedure (reconstructed compose, secret template,
   restore command).
5. **Total-loss scenario**: rebuild sequence with cumulative measured times.
6. **Changes since the previous export**: the drift recorded since the last
   runbook, as the Timeline page shows it; the specifics behind the
   staleness flag.

## Customizing the layout

Both templates can be overridden without rebuilding: drop your own
`runbook.md.tmpl` or `runbook.html.tmpl` into `<data>/templates/` and Refloat
renders from those instead of the built-in defaults. They are Go
`text/template` (Markdown) and `html/template` (HTML) over the same document
model; the HTML template's values are auto-escaped, so lab-derived strings
can't inject markup.
