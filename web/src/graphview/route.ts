// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Edge routes from the layout: elk routes every edge orthogonally around
// the cards, and these helpers turn a route's points into an SVG path
// with rounded bends, and find where its label sits.

export interface Point {
  x: number;
  y: number;
}

/** A polyline as a path whose bends are rounded with radius r (less
 *  where a segment is too short to hold it). */
export function roundedPath(points: Point[], r = 10): string {
  if (points.length === 0) return "";
  const [first] = points;
  let d = `M ${fmt(first.x)} ${fmt(first.y)}`;
  for (let i = 1; i < points.length - 1; i++) {
    const prev = points[i - 1];
    const at = points[i];
    const next = points[i + 1];
    const inLen = dist(prev, at);
    const outLen = dist(at, next);
    const k = Math.min(r, inLen / 2, outLen / 2);
    if (k < 0.5) {
      d += ` L ${fmt(at.x)} ${fmt(at.y)}`;
      continue;
    }
    const a = toward(at, prev, k);
    const b = toward(at, next, k);
    d += ` L ${fmt(a.x)} ${fmt(a.y)} Q ${fmt(at.x)} ${fmt(at.y)} ${fmt(b.x)} ${fmt(b.y)}`;
  }
  const last = points[points.length - 1];
  if (points.length > 1) d += ` L ${fmt(last.x)} ${fmt(last.y)}`;
  return d;
}

/** The point halfway along the polyline. */
export function midpoint(points: Point[]): Point {
  if (points.length === 0) return { x: 0, y: 0 };
  let total = 0;
  for (let i = 1; i < points.length; i++) total += dist(points[i - 1], points[i]);
  let left = total / 2;
  for (let i = 1; i < points.length; i++) {
    const seg = dist(points[i - 1], points[i]);
    if (seg >= left && seg > 0) return toward(points[i - 1], points[i], left);
    left -= seg;
  }
  return points[points.length - 1];
}

function dist(a: Point, b: Point): number {
  return Math.hypot(b.x - a.x, b.y - a.y);
}

function toward(from: Point, to: Point, len: number): Point {
  const d = dist(from, to);
  if (d === 0) return { ...from };
  return { x: from.x + ((to.x - from.x) * len) / d, y: from.y + ((to.y - from.y) * len) / d };
}

function fmt(n: number): string {
  return String(Math.round(n * 10) / 10);
}
