// Copyright The Refloat Authors
// SPDX-License-Identifier: AGPL-3.0-only

// Typed client for the Refloat API. Same-origin, cookie sessions.

export class ApiError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const init: RequestInit = { method, credentials: "same-origin" };
  if (body !== undefined) {
    init.headers = { "Content-Type": "application/json" };
    init.body = JSON.stringify(body);
  }
  const resp = await fetch(path, init);
  const text = await resp.text();
  if (!resp.ok) {
    const { code, message } = parseError(text, resp.statusText);
    throw new ApiError(resp.status, code, message);
  }
  return text ? (JSON.parse(text) as T) : (undefined as T);
}

/** Reads the server's error envelope, {"error": {"code", "message"}}. */
export function parseError(text: string, fallback: string): { code: string; message: string } {
  try {
    const parsed = JSON.parse(text) as { error?: { code?: string; message?: string } };
    if (parsed.error && typeof parsed.error === "object") {
      return { code: parsed.error.code ?? "error", message: parsed.error.message ?? (text || fallback) };
    }
  } catch {
    /* non-JSON error body */
  }
  return { code: "error", message: text || fallback };
}

export const get = <T>(path: string) => request<T>("GET", path);
export const post = <T>(path: string, body?: unknown) => request<T>("POST", path, body);
export const put = <T>(path: string, body?: unknown) => request<T>("PUT", path, body);
export const patch = <T>(path: string, body?: unknown) => request<T>("PATCH", path, body);
export const del = <T>(path: string) => request<T>("DELETE", path);

// ---- Types mirroring the Go API ----

export interface AuthStatus {
  setup_required: boolean;
  /** The server runs the simulated demo lab: no sign-in, nothing real. */
  demo?: boolean;
}
export interface User {
  id: string;
  username: string;
}

export interface RPO {
  mapped: boolean;
  measured_seconds?: number;
  newest_snapshot?: string;
  policy_seconds: number;
  breach: boolean;
}

export interface ScoreInputs {
  deepest_level: number;
  last_pass?: string;
  w_depth: number;
  recency_decay: number;
  rpo_factor: number;
  volume_coverage: number;
}
export interface Score {
  score: number;
  inputs: ScoreInputs;
}

export interface Service {
  id: string;
  name: string;
  display_name?: string;
  tier: string;
  origin: string;
  notes?: string;
  created_at: string;
}
export interface ServiceListItem extends Service {
  member_count: number;
  live_members: number;
  rpo: RPO;
  score: Score;
  pending_triage: number;
}

export interface Entity {
  id: string;
  kind: string;
  natural_key: string;
  source: string;
  attrs: Record<string, unknown>;
  first_seen: string;
  last_seen: string;
  deleted_at?: string;
}

export interface Edge {
  id: string;
  src: string;
  dst: string;
  kind: string;
  provenance: string;
  confidence: number;
  rule_id?: string;
  explanation?: string;
}

export interface Mapping {
  id: string;
  service_id: string;
  kind: string;
  subject: string;
  status: string;
  confidence: number;
  rationale?: string;
  created_at: string;
}

export interface ServiceDetail {
  service: Service;
  members: Entity[];
  mappings: Mapping[];
  rpo: RPO;
  score: Score;
}

export interface TriageItem extends Mapping {
  service_name: string;
  parsed_subject: { repo_id: string; path: string };
}

export interface BackupRepo {
  id: string;
  kind: string;
  uri: string;
  /** The URI with any embedded credentials masked: show this one. */
  display_uri?: string;
  created_at: string;
  status: RepoStatus;
}

/** Whether a repository can be read: the outcome of the last attempt. */
export interface RepoStatus {
  state: "unchecked" | "pending" | "ok" | "failed";
  checked_at?: string;
  /** What the backup tool said, without credentials. */
  error?: string;
  snapshots?: number;
  /** Only the newest snapshots were counted. */
  partial?: boolean;
  /** Snapshots of interrupted backups, newer than the last full one of the same paths. */
  unfinished?: number;
}

/** Whether a drill can use a runner: the outcome of trying its address. */
export interface RunnerCheck {
  /** limited: drills run, but record less. */
  state: "ok" | "limited" | "failed";
  /** What is wrong and what to do. */
  error?: string;
  engine?: { version: string; os: string; arch: string };
  checked_at: string;
}

/** How to show a repository's address: masked, never with credentials. */
export function repoAddress(r: BackupRepo): string {
  return r.display_uri ?? r.uri;
}

export interface CollectorStatus {
  last_run?: string;
  ok: boolean;
  error?: string;
  duration_ms: number;
  entities: number;
  edges: number;
}

export interface Drill {
  id: string;
  service_id: string;
  level: number;
  schedule: string;
  enabled: boolean;
  budgets?: unknown;
  window_start?: string;
  window_end?: string;
  runner?: string;
  created_at: string;
}

export interface DrillRun {
  id: string;
  drill_id: string;
  started_at: string;
  finished_at?: string;
  status: string;
  failure_kind?: string;
  rto_ms?: number;
  metrics?: Record<string, unknown>;
  evidence_path?: string;
  summary?: string;
}

// evidenceNote says what a passed L1 or L4 run rests on ("open port only: ..."),
// or "" for other runs.
export function evidenceNote(run: DrillRun): string {
  const note = run.metrics?.evidence_note;
  return run.status === "passed" && typeof note === "string" ? note : "";
}

// Recovery closure report of an L4 run (internal/closure.Report).
export interface ClosureFinding {
  kind: string;
  severity: "blocker" | "gap" | "info";
  subject: string;
  detail: string;
  fix: string;
}
export interface ClosureReport {
  service: string;
  recovery_point?: string;
  skew_ns: number;
  findings: ClosureFinding[];
}

export interface RunbookExport {
  id: string;
  created_at: string;
  format: string;
  path: string;
  graph_hash: string;
  stale: boolean;
}

export interface NotificationEntry {
  id: number;
  ts: string;
  kind: string;
  payload: { title?: string; body?: string };
  delivered: boolean;
  error?: string;
}

export interface SelfDrillEntry extends Drill {
  last_run?: DrillRun;
}
export interface SelfDrillStatus {
  configured: boolean;
  data_dir: string;
  age_key_in_data_dir: boolean;
  service_id?: string;
  repo_id?: string;
  path?: string;
  rpo?: RPO;
  drills?: SelfDrillEntry[];
}

export interface GraphPayload {
  nodes: Entity[];
  edges: Edge[];
  hash: string;
}

export interface Impact {
  root: Entity;
  affected: Entity[] | null;
  by_kind: Record<string, Entity[]>;
  count: number;
}

export interface Version {
  version: string;
  commit: string;
  source_url: string;
}

export interface ProbeSpec {
  name: string;
  version: string;
  source: string;
  spec: unknown;
}

export type ChangeType = "appeared" | "changed" | "disappeared";

export interface GraphChange {
  id: number;
  cycle_ts: string;
  source: string;
  object_type: "entity" | "edge";
  change_type: ChangeType;
  kind: string;
  label: string;
  ref_id?: string;
  detail?: { fields?: string[] };
  created_at: string;
}

export interface TimelineCycle {
  cycle_ts: string;
  sources: string[];
  counts: Partial<Record<ChangeType, number>>;
  changes: GraphChange[];
}

export interface Timeline {
  cycles: TimelineCycle[];
  total: number;
}

// ---- API surface ----

export const api = {
  version: () => get<Version>("/api/v1/version"),
  authStatus: () => get<AuthStatus>("/api/v1/auth/status"),
  me: () => get<User>("/api/v1/auth/me"),
  setup: (username: string, password: string) =>
    post<User>("/api/v1/auth/setup", { username, password }),
  login: (username: string, password: string) =>
    post<User>("/api/v1/auth/login", { username, password }),
  logout: () => post("/api/v1/auth/logout"),

  services: () => get<ServiceListItem[]>("/api/v1/services"),
  service: (id: string) => get<ServiceDetail>(`/api/v1/services/${id}`),
  updateService: (id: string, body: { display_name?: string; tier?: string; notes?: string }) =>
    patch(`/api/v1/services/${id}`, body),

  triage: () => get<TriageItem[]>("/api/v1/triage"),
  decide: (id: string, decision: "confirm" | "reject") =>
    post(`/api/v1/triage/${id}`, { decision }),
  createMapping: (service_id: string, repo_id: string, path: string) =>
    post("/api/v1/mappings", { service_id, repo_id, path }),

  repos: () => get<BackupRepo[]>("/api/v1/repos"),
  createRepo: (kind: string, uri: string, password: string, env?: Record<string, string>) =>
    post<BackupRepo>("/api/v1/repos", { kind, uri, password, env }),
  deleteRepo: (id: string) => del(`/api/v1/repos/${id}`),

  collectors: () => get<Record<string, CollectorStatus>>("/api/v1/collectors"),
  collectNow: (name: string) => post(`/api/v1/collect/${name}`),

  drills: () => get<Drill[]>("/api/v1/drills"),
  drillRunners: () => get<{ runners: string[] }>("/api/v1/drill-runners"),
  checkRunner: (name: string) => post<RunnerCheck>(`/api/v1/drill-runners/${encodeURIComponent(name)}/check`),
  createDrill: (body: { service_id: string; level: number; schedule?: string; runner?: string }) =>
    post<Drill>("/api/v1/drills", body),
  updateDrill: (id: string, body: { schedule?: string; enabled?: boolean; runner?: string }) =>
    patch(`/api/v1/drills/${id}`, body),
  deleteDrill: (id: string) => del(`/api/v1/drills/${id}`),
  runDrill: (id: string) => post<{ run_id: string }>(`/api/v1/drills/${id}/run`),
  drillRuns: (params?: { service_id?: string; drill_id?: string }) => {
    const q = new URLSearchParams(params as Record<string, string>).toString();
    return get<DrillRun[]>(`/api/v1/drill-runs${q ? "?" + q : ""}`);
  },
  drillRun: (id: string) => get<DrillRun>(`/api/v1/drill-runs/${id}`),

  selfDrill: () => get<SelfDrillStatus>("/api/v1/self-drill"),
  setupSelfDrill: (repo_id: string, path: string) =>
    post<SelfDrillStatus>("/api/v1/self-drill", { repo_id, path }),
  transcript: async (id: string) => {
    const resp = await fetch(`/api/v1/drill-runs/${id}/transcript`, { credentials: "same-origin" });
    if (!resp.ok) throw new ApiError(resp.status, "error", "transcript unavailable");
    return resp.text();
  },
  closure: (id: string) => get<ClosureReport>(`/api/v1/drill-runs/${id}/closure`),

  runbookExports: () => get<RunbookExport[]>("/api/v1/runbook/exports"),
  exportRunbook: () => post<RunbookExport>("/api/v1/runbook/exports"),

  notifications: () => get<NotificationEntry[]>("/api/v1/notifications"),
  testNotification: () => post("/api/v1/notifications/test"),
  putNtfyToken: (token: string) => put("/api/v1/notifications/token", { token }),
  deleteNtfyToken: () => del("/api/v1/notifications/token"),

  probes: () => get<ProbeSpec[]>("/api/v1/probes"),

  metricsStatus: () =>
    get<{ enabled: boolean; token_configured: boolean; endpoint: string }>("/api/v1/metrics/status"),
  putMetricsToken: (token: string) => put("/api/v1/metrics/token", { token }),
  deleteMetricsToken: () => del("/api/v1/metrics/token"),

  settings: () => get<Record<string, unknown>>("/api/v1/settings"),
  putSetting: (key: string, value: unknown) => put<{ status: string; token_deleted?: boolean }>(`/api/v1/settings/${key}`, value),

  graph: (params?: string) => get<GraphPayload>(`/api/v1/graph${params ?? ""}`),
  impact: (id: string) => get<Impact>(`/api/v1/impact/${id}`),

  timeline: (params?: {
    days?: number;
    type?: string;
    kind?: string;
    object?: "entity" | "edge";
    service?: string;
    limit?: number;
  }) => {
    const q = new URLSearchParams();
    if (params?.days) q.set("days", String(params.days));
    if (params?.type) q.set("type", params.type);
    if (params?.kind) q.set("kind", params.kind);
    if (params?.object) q.set("object", params.object);
    if (params?.service) q.set("service", params.service);
    if (params?.limit) q.set("limit", String(params.limit));
    const s = q.toString();
    return get<Timeline>(`/api/v1/timeline${s ? "?" + s : ""}`);
  },
};

// ---- formatting helpers shared by views ----

export function fmtDuration(seconds: number): string {
  if (seconds < 90) return `${Math.round(seconds)}s`;
  if (seconds < 5400) return `${Math.round(seconds / 60)}m`;
  if (seconds < 172800) return `${(seconds / 3600).toFixed(1)}h`;
  return `${(seconds / 86400).toFixed(1)}d`;
}

export function fmtWhen(ts?: string): string {
  if (!ts) return "never";
  const d = new Date(ts);
  return isNaN(d.getTime()) ? ts : d.toLocaleString();
}

// closureSeverityClass colours a closure finding with the state tokens
// (web/src/style.css): blockers failed, gaps late, notes muted.
export function closureSeverityClass(severity: string): string {
  if (severity === "blocker") return "text-failed";
  if (severity === "gap") return "text-late";
  return "text-muted";
}

export const levelNames: Record<number, string> = {
  0: "L0 · Config resurrection",
  1: "L1 · Repo integrity",
  2: "L2 · Sample restore",
  3: "L3 · Data-store restore",
  4: "L4 · Full resurrection",
};
