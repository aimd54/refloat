# Graph view: v0.2 design note

The interactive entity-graph view was the one UI cut from v0.1 (deviation 3
in `deviations-v0.1.md`): the data model, provenance tracking, impact
analysis, and JSON export all shipped, but the only rendering was the static
Mermaid diagram embedded in the runbook. This milestone adds the interactive
view on top of the existing API, no backend changes.

## Scope

In: a read-only visualization of `GET /api/v1/graph` with selection,
filtering, and impact highlighting driven by `GET /api/v1/impact/{id}`.

Out (stay on the roadmap): graph editing, manual edge assertion from the
canvas, the what-if simulator (v0.4), timeline/history playback.

## Decisions

1. **Cytoscape.js + fcose layout, npm-bundled.** The design doc named
   cytoscape; canvas rendering handles a few thousand elements comfortably,
   and both packages are MIT. Bundled through Vite like everything else,
   with no CDN or remote assets (air-gap rule).
2. **Provenance is a first-class visual.** Edge line style encodes it:
   observed = solid, inferred = dashed, asserted = long-dash in the accent
   color. Edge width scales with confidence. Node color encodes kind, with
   a legend. Deleted entities are excluded (API default).
3. **Selection opens an evidence panel, not a tooltip.** Clicking a node
   shows kind, natural key, source, first/last seen, attributes, and every
   edge with its provenance, confidence, rule id, and explanation, the
   same "why does this edge exist" answer the design demands ([Entity graph and inference](design-v0.1.md#entity-graph-and-inference)).
4. **Impact mode reuses the API, not a client-side traversal.** "Show
   impact" calls `/api/v1/impact/{id}` and highlights the affected set,
   dimming the rest. One implementation of the reachability semantics,
   server-side, already tested.
5. **Filters are client-side.** Kind chips, provenance toggles, a minimum
   confidence slider, and substring search operate on the already-fetched
   graph. The dataset is homelab-sized; refetching per filter would add
   latency for nothing. Hidden nodes take their edges with them. The
   `BackupSnapshot` kind starts toggled off: a seasoned restic repo carries
   hundreds of snapshot nodes that swamp the topology; one chip brings
   them back. A "hide isolated" toggle (off by default) additionally drops
   nodes with no surviving edge and no place in a compound box. Dangling
   volumes and unused default networks are real inventory worth surfacing,
   but they shouldn't be allowed to crowd the topology when you're reading
   dependencies.
6. **Live updates preserve the mental map.** The existing SSE invalidation
   (`collector.finished` → `["graph"]` query) refetches automatically. The
   first render runs fcose from random positions; refreshes re-run it with
   `randomize: false` so surviving nodes stay roughly where they were. The
   graph hash is shown so the view ties into the same staleness story as
   the runbook.
7. **Accessibility limitation, documented.** A canvas graph is inherently
   pointer-driven. The keyboard/text path is: filters and search are
   regular form controls, the selection panel is plain markup, and the
   full graph remains available as JSON export and through the Services
   and Triage list views.
8. **`MEMBER_OF` is containment, not an arrow.** Containers draw inside a
   translucent box for their compose project, snapshots inside their repo:
   the boxes replace the `MEMBER_OF` edges on canvas (the evidence panel
   still lists them). Filtering a box's kind turns it invisible-but-present
   rather than `display: none`, which in cytoscape would take every member
   down with it.
9. **The kind palette is validated, not eyeballed.** Only six kinds compete
   for hue as dots (Container sky, Network green, Endpoint violet, Volume
   orange, BindMount rose, BackupSnapshot emerald): Host is the single
   neutral-gray hexagon per engine and the two box kinds read by geometry.
   The six were checked with a CVD-simulation validator (protan/deutan ΔE,
   normal-vision floor, lightness band, chroma floor, contrast) against
   both the white and neutral-900 canvases, over the pairs that actually
   co-occur on canvas. One pair sits in the floor band (Volume ↔ Snapshot
   under protanopia) and carries mandatory secondary encoding: the snapshot
   diamond, its label, and its placement inside the repo box. BindMount is
   additionally a square so the storage kinds never rely on hue alone.

## Card view revision (M14)

The dot-and-box rendering above shipped first (M13). The view was then
rebuilt around **node cards** (inspired by the visual language of modern
homelab canvas tools, not copied from any of them) on **Vue Flow**, with
cytoscape removed:

1. **Cards instead of dots.** Every entity renders as a small card: kind
   icon (hand-rolled inline SVGs, no icon dependency), name, and two or
   three key facts chosen per kind (`web/src/graphview/cards.ts`):
   container state and image, endpoint bindings, volume driver, repo URI
   and snapshot count. Facts fade out below ~55% zoom; the box stays.
2. **Live status LEDs.** Container cards carry a dot fed by the collected
   `state`/`health` attrs: green running-and-healthy, amber restarting or
   unhealthy, gray stopped. Observed truth only, no polling from the
   browser.
3. **DOM nodes, canvas gone.** Vue Flow renders nodes as real Vue
   components, which retires the "canvas is pointer-only" accessibility
   caveat from decision 7 and gives every card honest text rendering,
   truncation, and theming.
4. **elk layered layout.** Vue Flow has no layout engine; elk (`layered`,
   `INCLUDE_CHILDREN` hierarchy) lays out cards and frames with real box
   sizes estimated up front (`web/src/graphview/layout.ts`).

   *Revised with the demo lab (M23).* A real lab is dominated by hubs:
   the host every container runs on, the network every service joins.
   Laid out with their edges, they pulled everything into two tall
   columns. Now:
   - **Hubs** are cards that five or more others point to. They are laid
     out without their edges, and those edges are drawn as quiet curves
     that light up when the hub is focused.
   - **Blocks.** Everything else splits into connected blocks, usually
     one per service. Each block gets its own elk run, and the blocks
     pack into rows aiming at a 1.6 aspect ratio. elk will not separate
     the components of a hierarchical graph itself.
   - **Edge routes.** elk routes the edges orthogonally around the cards,
     each with its own attachment point. The routes are drawn with
     rounded bends (`RoutedEdge.vue`).
   - **Hidden kinds take no room.** Toggling a kind lays out again.
   - **Deterministic layout.** elk's interactive strategies, once used to
     keep cards still across refreshes, refuse graphs with frames. So the
     layout is deterministic instead: the same visible graph always gets
     the same drawing, a live change moves only its own block, and
     "Re-layout" is gone.
   - **Focus.** Hovering or selecting a card draws its edges in the accent
     above the rest and fades what it does not touch.
5. **Frames instead of compound boxes.** Compose projects and backup repos
   render as translucent frames sized by elk (decision 8's semantics
   carry over: `MEMBER_OF` is containment; a filtered-out frame ghosts
   rather than hiding its members).
6. **Shape encoding retired.** Decision 9's palette validation stands, but
   the secondary encoding is now stronger than shapes ever were: every
   card permanently shows its kind icon and label.
7. **Read-only stays read-only.** Dragging, connecting, and editing are
   disabled; the graph is observed truth, not a drawing surface.

## Testing

The pure modules (`elements.ts` filters/labels, `cards.ts` facts/LEDs,
`flow.ts` transform, `layout.ts` with real elk runs) carry vitest
coverage; `vue-tsc` and the production build gate the commit as usual. No
Go changes, so the Go suite is unaffected (run anyway before committing).
