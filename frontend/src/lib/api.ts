// Typed client for the Go JSON API (see internal/httpserver/api.go).
// Same-origin, cookie session auth; every request sends credentials.
let unauthorizedHandler: (() => void) | null = null;

// onUnauthorized registers a global session-expiry hook (wired once in
// App.svelte): any 401 bounces to the login page instead of surfacing
// per-page "unauthorized" errors.
export function onUnauthorized(fn: (() => void) | null) {
  unauthorizedHandler = fn;
}

async function req<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: "include",
    headers: { "Content-Type": "application/json", ...(init?.headers ?? {}) },
    ...init,
  });
  if (res.status === 401) {
    try {
      unauthorizedHandler?.();
    } catch {
      // A failing hook must never mask the original error.
    }
    throw new ApiError("unauthorized", 401);
  }
  let body: unknown = null;
  try {
    body = await res.json();
  } catch {
    body = null;
  }
  if (!res.ok) {
    const msg =
      typeof body === "object" && body !== null && "error" in body
        ? String((body as { error: unknown }).error)
        : `request failed (${res.status})`;
    throw new ApiError(msg, res.status);
  }
  return body as T;
}

export class ApiError extends Error {
  status: number;
  constructor(message: string, status: number) {
    super(message);
    this.status = status;
  }
}

export interface PerfParams {
  environment?: string;
  kind?: string;
  order?: string;
}

function perfSuffix(opts?: PerfParams): string {
  const qs = new URLSearchParams();
  if (opts?.environment) qs.set("environment", opts.environment);
  if (opts?.kind) qs.set("kind", opts.kind);
  if (opts?.order) qs.set("order", opts.order);
  const s = qs.toString();
  return s ? `&${s}` : "";
}

function metricSuffix(params?: MetricQueryParams): string {
  if (!params) return "";
  const qs = new URLSearchParams();
  if (params.period) qs.set("period", params.period);
  if (params.environment) qs.set("environment", params.environment);
  if (params.name) qs.set("name", params.name);
  if (params.type) qs.set("type", params.type);
  if (params.unit !== undefined) qs.set("unit", params.unit);
  if (params.anyUnit) qs.set("any_unit", "true");
  if (params.aggregate) {
    const agg = Array.isArray(params.aggregate) ? params.aggregate.join(",") : params.aggregate;
    if (agg) qs.set("aggregate", agg);
  }
  if (params.groupBy) qs.set("group_by", params.groupBy);
  if (params.attributes) qs.set("attributes", params.attributes);
  if (params.sort) qs.set("sort", params.sort);
  if (params.limit) qs.set("limit", String(params.limit));
  if (params.offset) qs.set("offset", String(params.offset));
  const s = qs.toString();
  return s ? `?${s}` : "";
}

export const api = {
  me: () => req<MeResponse>("/api/v1/me"),
  saveMe: (input: { clock24h: boolean | null }) =>
    req<MeResponse>("/api/v1/me", {
      method: "PATCH",
      body: JSON.stringify(input),
    }),
  login: (username: string, password: string) =>
    req<LoginResponse>("/api/v1/login", {
      method: "POST",
      body: JSON.stringify({ username, password }),
    }),
  login2fa: (challenge: string, code: string) =>
    req<{ ok: boolean }>("/api/v1/login/2fa", {
      method: "POST",
      body: JSON.stringify({ challenge, code }),
    }),
  logout: () =>
    req<{ ok: boolean }>("/api/v1/logout", { method: "POST", body: "{}" }),

  passkeyConfig: () => req<PasskeyConfig>("/api/v1/passkeys/config"),
  passkeyStatus: () => req<PasskeyStatus>("/api/v1/passkeys/status"),
  passkeyRegisterBegin: () =>
    req<PasskeyRegisterBegin>("/api/v1/passkeys/register/begin", {
      method: "POST",
      body: "{}",
    }),
  passkeyRegisterFinish: (ceremony: string, name: string, credential: unknown) =>
    req<{ ok: boolean; passkey: PasskeyRecord }>("/api/v1/passkeys/register/finish", {
      method: "POST",
      body: JSON.stringify({ ceremony, name, credential }),
    }),
  passkeyDelete: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/passkeys/${id}`, { method: "DELETE" }),
  passkeyRename: (id: number, name: string) =>
    req<{ ok: boolean }>(`/api/v1/passkeys/${id}`, { method: "PATCH", body: JSON.stringify({ name }) }),
  passkeyLoginBegin: (conditional = false) =>
    req<PasskeyLoginBegin>("/api/v1/passkeys/login/begin", {
      method: "POST",
      body: JSON.stringify({ conditional }),
    }),
  passkeyLoginFinish: (ceremony: string, credential: unknown) =>
    req<{ ok: boolean }>("/api/v1/passkeys/login/finish", {
      method: "POST",
      body: JSON.stringify({ ceremony, credential }),
    }),
  passkeyRecoveryLogin: (username: string, code: string) =>
    req<{ ok: boolean }>("/api/v1/passkeys/login/recovery", {
      method: "POST",
      body: JSON.stringify({ username, code }),
    }),
  passkeyPasswordlessEnable: (password: string) =>
    req<{ ok: boolean; recoveryCodes: string[] }>("/api/v1/passkeys/passwordless/enable", {
      method: "POST",
      body: JSON.stringify({ password }),
    }),
  passkeyPasswordlessDisable: (password: string) =>
    req<{ ok: boolean }>("/api/v1/passkeys/passwordless/disable", {
      method: "POST",
      body: JSON.stringify({ password }),
    }),
  passkeyRecoveryRegenerate: (password: string) =>
    req<{ ok: boolean; recoveryCodes: string[] }>("/api/v1/passkeys/recovery-codes/regenerate", {
      method: "POST",
      body: JSON.stringify({ password }),
    }),
  resetUserPasskeys: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/users/${id}/passkeys/reset`, {
      method: "POST",
      body: "{}",
    }),

  twofaStatus: () => req<TwoFAStatus>("/api/v1/2fa/status"),
  twofaBegin: (challenge?: string) =>
    req<TwoFABegin>("/api/v1/2fa/setup/begin", {
      method: "POST",
      body: JSON.stringify(challenge ? { challenge } : {}),
    }),
  twofaConfirm: (code: string, challenge?: string) =>
    req<{ ok: boolean; recoveryCodes: string[] }>("/api/v1/2fa/setup/confirm", {
      method: "POST",
      body: JSON.stringify(challenge ? { code, challenge } : { code }),
    }),
  twofaDisable: (password: string) =>
    req<{ ok: boolean }>("/api/v1/2fa/disable", {
      method: "POST",
      body: JSON.stringify({ password }),
    }),
  twofaRegenCodes: (password: string) =>
    req<{ ok: boolean; recoveryCodes: string[] }>("/api/v1/2fa/recovery-codes/regenerate", {
      method: "POST",
      body: JSON.stringify({ password }),
    }),
  resetUser2fa: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/users/${id}/2fa/reset`, {
      method: "POST",
      body: "{}",
    }),
  security: () => req<SecurityPolicy>("/api/v1/settings/security"),
  saveSecurity: (require2fa: boolean) =>
    req<SecurityPolicy>("/api/v1/settings/security", {
      method: "PUT",
      body: JSON.stringify({ require2fa }),
    }),
  ssoConfig: () => req<SSOConfig>("/api/v1/sso/config"),
  ssoSettings: () => req<SSOSettings>("/api/v1/settings/sso"),
  saveSSOSettings: (passwordLoginDisabled: boolean) =>
    req<SSOSettings>("/api/v1/settings/sso", {
      method: "PUT",
      body: JSON.stringify({ passwordLoginDisabled }),
    }),

  auditLog: (params?: { action?: string; limit?: number; offset?: number }) => {
    const qs = new URLSearchParams();
    if (params?.action) qs.set("action", params.action);
    if (params?.limit) qs.set("limit", String(params.limit));
    if (params?.offset) qs.set("offset", String(params.offset));
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return req<AuditLogData>(`/api/v1/audit-log${suffix}`);
  },

  dashboard: (range: string) =>
    req<DashboardData>(`/api/v1/dashboard?range=${encodeURIComponent(range)}`),

  issues: (params: URLSearchParams) =>
    req<IssuesData>(`/api/v1/issues?${params.toString()}`),
  issue: (id: number | string, eventId?: string) =>
    req<IssueDetail>(
      `/api/v1/issues/${id}${eventId ? `?event=${encodeURIComponent(eventId)}` : ""}`,
    ),
  addIssueNote: (id: number | string, body: string) =>
    req<IssueNote>(`/api/v1/issues/${id}/notes`, {
      method: "POST",
      body: JSON.stringify({ body }),
    }),
  deleteIssueNote: (id: number | string, noteId: number) =>
    req<{ ok: boolean }>(`/api/v1/issues/${id}/notes/${noteId}`, {
      method: "DELETE",
    }),
  setIssueStatus: (id: number | string, status: string, opts?: StatusOptions) =>
    req<{ ok: boolean }>(`/api/v1/issues/${id}/status`, {
      method: "POST",
      body: JSON.stringify({ status, ...opts }),
    }),
  bulkIssueStatus: (ids: number[], status: string, opts?: StatusOptions) =>
    req<{ ok: boolean }>("/api/v1/issues/bulk", {
      method: "POST",
      body: JSON.stringify({ ids, status, ...opts }),
    }),
  mergeIssues: (winnerId: number, loserIds: number[]) =>
    req<{ ok: boolean; id: number; eventCount: number }>("/api/v1/issues/merge", {
      method: "POST",
      body: JSON.stringify({ winnerId, loserIds }),
    }),

  savedViews: (scope: SavedViewScope, projectId?: number | null) => {
    const qs = new URLSearchParams();
    qs.set("scope", scope);
    if (projectId) qs.set("projectId", String(projectId));
    return req<{ views: SavedView[] }>(`/api/v1/saved-views?${qs.toString()}`);
  },
  createSavedView: (input: SavedViewInput) =>
    req<SavedView>("/api/v1/saved-views", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  updateSavedView: (id: number, input: SavedViewInput) =>
    req<SavedView>(`/api/v1/saved-views/${id}`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  deleteSavedView: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/saved-views/${id}`, { method: "DELETE" }),

  savedViewDefault: (scope: SavedViewScope, projectId?: number | null) => {
    const qs = new URLSearchParams();
    qs.set("scope", scope);
    if (projectId) qs.set("projectId", String(projectId));
    return req<SavedView>(`/api/v1/saved-views/default?${qs.toString()}`);
  },
  setSavedViewDefault: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/saved-views/${id}/default`, { method: "PUT" }),

  projects: ((params?: { page?: number; perPage?: number; query?: string; platform?: string; seen?: string; statsPeriod?: string }) => {
    const qs = new URLSearchParams();
    if (params?.page) qs.set("page", String(params.page));
    if (params?.perPage) qs.set("per_page", String(params.perPage));
    if (params?.query) qs.set("query", params.query);
    if (params?.platform) qs.set("platform", params.platform);
    if (params?.seen) qs.set("seen", params.seen);
    if (params?.statsPeriod) qs.set("stats_period", params.statsPeriod);
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    // No params: legacy bare array for nav/pickers. With params: paginated envelope.
    if (!params || Object.keys(params).every((k) => (params as Record<string, unknown>)[k] === undefined)) {
      return req<ProjectListItem[]>(`/api/v1/projects${suffix}`);
    }
    return req<ProjectsPage>(`/api/v1/projects${suffix}`);
  }) as {
    (): Promise<ProjectListItem[]>;
    (params: { page?: number; perPage?: number; query?: string; platform?: string; seen?: string; statsPeriod?: string }): Promise<ProjectsPage>;
  },
  createProject: (input: {
    name: string;
    slug: string;
    defaultEnvironment?: string;
    platform?: string;
    retentionDays?: number;
    logo?: string;
  }) =>
    req<ProjectDetail>("/api/v1/projects", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  project: (id: number | string) => req<ProjectDetail>(`/api/v1/projects/${id}`),
  testEvent: (id: number | string) =>
    req<{ issueId: number }>(`/api/v1/projects/${id}/test-event`, {
      method: "POST",
      body: "{}",
    }),
  updateProject: (
    id: number | string,
    input: {
      name?: string;
      defaultEnvironment?: string;
      platform?: string;
      retentionDays?: number;
      autoResolveAfterSeconds?: number;
      enabled?: boolean;
      logo?: string;
    },
  ) =>
    req<ProjectDetail>(`/api/v1/projects/${id}`, {
      method: "PATCH",
      body: JSON.stringify(input),
    }),
  rotateProjectKey: (id: number | string) =>
    req<{ publicKey: string; dsn: string }>(`/api/v1/projects/${id}/rotate`, {
      method: "POST",
      body: "{}",
    }),
  deleteProject: (id: number | string) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}`, { method: "DELETE" }),

  platforms: () => req<Platform[]>("/api/v1/platforms"),

  projectOverview: (id: number | string, period: string) =>
    req<ProjectOverview>(`/api/v1/projects/${id}/overview?period=${encodeURIComponent(period)}`),

  projectReleases: (id: number | string) =>
    req<ReleaseHealth[]>(`/api/v1/projects/${id}/releases`),

  projectRelease: (id: number | string, release: string) =>
    req<ReleaseDetail>(`/api/v1/projects/${id}/releases/${encodeURIComponent(release)}`),

  projectLogs: (id: number | string, params?: {
    level?: string | string[];
    environment?: string | string[];
    q?: string | string[];
    trace?: string | string[];
    attributes?: string | string[];
    attr?: string;
    limit?: number;
    offset?: number;
  }) => {
    const qs = new URLSearchParams();
    const add = (key: string, value?: string | string[]) => {
      if (Array.isArray(value)) {
        for (const v of value) if (v) qs.append(key, v);
      } else if (value) {
        qs.append(key, value);
      }
    };
    add("level", params?.level);
    add("environment", params?.environment);
    add("q", params?.q);
    add("trace", params?.trace);
    add("attributes", params?.attributes);
    add("attr", params?.attr);
    if (params?.limit) qs.set("limit", String(params.limit));
    if (params?.offset) qs.set("offset", String(params.offset));
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return req<LogEntry[]>(`/api/v1/projects/${id}/logs${suffix}`);
  },

  projectTraces: (id: number | string, params?: {
    limit?: number;
    offset?: number;
    period?: string;
    q?: string;
    environment?: string | string[];
    release?: string;
    status?: string;
    minDurationMs?: number;
    sort?: string;
  }) => {
    const qs = new URLSearchParams();
    if (params?.limit) qs.set("limit", String(params.limit));
    if (params?.offset) qs.set("offset", String(params.offset));
    if (params?.period) qs.set("period", params.period);
    if (params?.q) qs.set("q", params.q);
    if (Array.isArray(params?.environment)) {
      for (const env of params.environment) if (env) qs.append("environment", env);
    } else if (params?.environment) {
      qs.set("environment", params.environment);
    }
    if (params?.release) qs.set("release", params.release);
    if (params?.status) qs.set("status", params.status);
    if (params?.minDurationMs) qs.set("min_duration_ms", String(params.minDurationMs));
    if (params?.sort) qs.set("sort", params.sort);
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return req<CappedList<TraceTransaction>>(`/api/v1/projects/${id}/traces${suffix}`);
  },

  projectTrace: (id: number | string, traceId: string) =>
    req<TraceDetail>(`/api/v1/projects/${id}/traces/${encodeURIComponent(traceId)}`),

  projectCrons: (id: number | string) =>
    req<CronMonitor[]>(`/api/v1/projects/${id}/crons`),
  createCron: (id: number | string, input: CronInput) =>
    req<CronMonitor>(`/api/v1/projects/${id}/crons`, {
      method: "POST",
      body: JSON.stringify(input),
    }),
  updateCron: (id: number | string, monitorId: number, input: CronInput) =>
    req<CronMonitor>(`/api/v1/projects/${id}/crons/${monitorId}`, {
      method: "PATCH",
      body: JSON.stringify(input),
    }),
  deleteCron: (id: number | string, monitorId: number) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/crons/${monitorId}`, { method: "DELETE" }),
  muteCron: (id: number | string, monitorId: number, minutes: number) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/crons/${monitorId}/mute`, {
      method: "POST",
      body: JSON.stringify({ minutes }),
    }),
  cronCheckins: (id: number | string, monitorId: number, limit?: number) =>
    req<CronCheckIn[]>(`/api/v1/projects/${id}/crons/${monitorId}/checkins${limit ? `?limit=${limit}` : ""}`),

  projectLatency: (id: number | string, period: string, opts?: PerfParams) =>
    req<LatencySummary>(`/api/v1/projects/${id}/latency?period=${encodeURIComponent(period)}${perfSuffix(opts)}`),

  projectPerformance: (id: number | string, period: string, opts?: PerfParams) =>
    req<PerformanceSummary>(`/api/v1/projects/${id}/performance?period=${encodeURIComponent(period)}${perfSuffix(opts)}`),

  projectQueries: (id: number | string, params?: { period?: string; sort?: string; order?: string; limit?: number; offset?: number }) => {
    const qs = new URLSearchParams();
    if (params?.period) qs.set("period", params.period);
    if (params?.sort) qs.set("sort", params.sort);
    if (params?.order) qs.set("order", params.order);
    if (params?.limit) qs.set("limit", String(params.limit));
    if (params?.offset) qs.set("offset", String(params.offset));
    const suffix = qs.toString() ? `?${qs.toString()}` : "";
    return req<CappedList<QueryStat>>(`/api/v1/projects/${id}/queries${suffix}`);
  },

  projectQuery: (id: number | string, hash: string, period: string) =>
    req<QueryDetailView>(`/api/v1/projects/${id}/queries/${encodeURIComponent(hash)}?period=${encodeURIComponent(period)}`),

  projectEndpointTimes: (id: number | string, period: string, opts?: PerfParams) =>
    req<EndpointTimesSummary>(`/api/v1/projects/${id}/endpoints?period=${encodeURIComponent(period)}${perfSuffix(opts)}`),

  projectWebVitals: (id: number | string, period: string) =>
    req<WebVitalsSummary>(`/api/v1/projects/${id}/web-vitals?period=${encodeURIComponent(period)}`),

  projectMetrics: (id: number | string, params?: MetricQueryParams) =>
    req<{ period: string; items: MetricSummary[] }>(`/api/v1/projects/${id}/metrics${metricSuffix(params)}`),

  projectMetricsOverview: (id: number | string, params?: MetricQueryParams) =>
    req<MetricsOverview>(`/api/v1/projects/${id}/metrics/overview${metricSuffix(params)}`),

  projectMetricTimeseries: (id: number | string, params: MetricQueryParams) =>
    req<MetricTimeseries>(`/api/v1/projects/${id}/metrics/timeseries${metricSuffix(params)}`),

  projectMetricAggregates: (id: number | string, params: MetricQueryParams) =>
    req<MetricAggregates>(`/api/v1/projects/${id}/metrics/aggregates${metricSuffix(params)}`),

  projectMetricSamples: (id: number | string, params: MetricQueryParams) =>
    req<MetricSampleList>(`/api/v1/projects/${id}/metrics/samples${metricSuffix(params)}`),

  projectMetricSample: (id: number | string, sampleId: number | string) =>
    req<MetricSampleDetail>(`/api/v1/projects/${id}/metrics/samples/${sampleId}`),

  projectMetricAttributes: (id: number | string, params: MetricQueryParams) =>
    req<{ attributes: { key: string; count: number }[]; environments: string[] }>(
      `/api/v1/projects/${id}/metrics/attributes${metricSuffix(params)}`,
    ),

  projectMetricMonitors: (id: number | string) =>
    req<MetricMonitor[]>(`/api/v1/projects/${id}/metric-monitors`),

  createMetricMonitor: (id: number | string, input: MetricMonitorInput) =>
    req<MetricMonitor>(`/api/v1/projects/${id}/metric-monitors`, {
      method: "POST",
      body: JSON.stringify(input),
    }),

  updateMetricMonitor: (id: number | string, monitorId: number, input: MetricMonitorInput) =>
    req<MetricMonitor>(`/api/v1/projects/${id}/metric-monitors/${monitorId}`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),

  deleteMetricMonitor: (id: number | string, monitorId: number) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/metric-monitors/${monitorId}`, { method: "DELETE" }),

  projectFeedback: (id: number | string) =>
    req<{ items: FeedbackItem[] }>(`/api/v1/projects/${id}/feedback`),

  projectNPlusOne: (id: number | string, period: string) =>
    req<{ period: string; items: NPlusOneEntry[] }>(`/api/v1/projects/${id}/n-plus-one?period=${encodeURIComponent(period)}`),

  projectForwarding: (id: number | string) =>
    req<ForwardingConfig>(`/api/v1/projects/${id}/forwarding`),
  saveProjectForwarding: (id: number | string, input: { dsn: string }) =>
    req<ForwardingConfig>(`/api/v1/projects/${id}/forwarding`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  deleteProjectForwarding: (id: number | string) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/forwarding`, { method: "DELETE" }),

  projectRepo: (id: number | string) =>
    req<RepoConfig | null>(`/api/v1/projects/${id}/repo`),
  saveProjectRepo: (id: number | string, input: { provider: string; baseUrl?: string; owner: string; repo: string; branch?: string; token?: string; labels?: string[]; titlePrefix?: string; footer?: string }) =>
    req<RepoConfig>(`/api/v1/projects/${id}/repo`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  deleteProjectRepo: (id: number | string) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/repo`, { method: "DELETE" }),
  testProjectRepo: (id: number | string) =>
    req<{ ok: boolean; message: string }>(`/api/v1/projects/${id}/repo/test`, {
      method: "POST",
      body: "{}",
    }),

  createIssueLink: (id: number | string, input: { title?: string; body?: string; assignee?: string }) =>
    req<IssueLink>(`/api/v1/issues/${id}/links`, {
      method: "POST",
      body: JSON.stringify(input),
    }),
  deleteIssueLink: (id: number | string, linkId: number) =>
    req<{ ok: boolean }>(`/api/v1/issues/${id}/links/${linkId}`, {
      method: "DELETE",
    }),

  projectSessionSummary: (id: number | string, period: string) =>
    req<SessionSummary>(`/api/v1/projects/${id}/sessions/summary?period=${encodeURIComponent(period)}`),

  sourceMaps: (projectId: number | string) =>
    req<SourceMapMeta[]>(`/api/v1/projects/${projectId}/sourcemaps`),
  uploadSourceMap: (projectId: number | string, input: { release: string; bundleUrl: string; content: string }) =>
    req<SourceMapMeta>(`/api/v1/projects/${projectId}/sourcemaps`, {
      method: "POST",
      body: JSON.stringify(input),
    }),
  deleteSourceMap: (projectId: number | string, mapId: number) =>
    req<{ ok: boolean }>(`/api/v1/projects/${projectId}/sourcemaps/${mapId}`, {
      method: "DELETE",
    }),

  settings: () => req<SettingsData>("/api/v1/settings"),
  saveTracing: (urlTemplate: string) =>
    req<SettingsData>("/api/v1/settings/tracing", {
      method: "PUT",
      body: JSON.stringify({ urlTemplate }),
    }),
  saveForgeTemplate: (template: ForgeTemplate) =>
    req<SettingsData>("/api/v1/settings/forge", {
      method: "PUT",
      body: JSON.stringify(template),
    }),

  mcpSettings: () => req<MCPSettings>("/api/v1/settings/mcp"),
  saveMCPSettings: (enabled: boolean) =>
    req<MCPSettings>("/api/v1/settings/mcp", {
      method: "PUT",
      body: JSON.stringify({ enabled }),
    }),
  mcpConnections: () => req<MCPConnections>("/api/v1/mcp/connections"),
  createMCPConnection: (input: MCPConnectionInput) =>
    req<MCPConnection>("/api/v1/mcp/connections", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  updateMCPConnection: (id: number, input: MCPConnectionInput) =>
    req<MCPConnection>(`/api/v1/mcp/connections/${id}`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  disconnectMCPConnection: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/mcp/connections/${id}`, { method: "DELETE" }),

  integrations: () => req<Integration[]>("/api/v1/integrations"),
  createIntegration: (input: IntegrationInput) =>
    req<Integration>("/api/v1/integrations", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  updateIntegration: (id: number, input: IntegrationInput) =>
    req<Integration>(`/api/v1/integrations/${id}`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  deleteIntegration: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/integrations/${id}`, {
      method: "DELETE",
    }),
  testIntegration: (id: number, routingOverride?: RoutingOverride) =>
    req<{ ok: boolean; message: string }>(
      `/api/v1/integrations/${id}/test`,
      { method: "POST", body: JSON.stringify({ routingOverride: routingOverride ?? {} }) },
    ),

  storage: () => req<StorageUsage>("/api/v1/storage"),
  storageSweep: () =>
    req<{ deleted: number; byProject: Record<string, number> }>(
      "/api/v1/storage/sweep",
      { method: "POST", body: "{}" },
    ),
  storageSummary: () => req<StorageSummary>("/api/v1/storage/summary"),
  storageProjects: () => req<ProjectStorage[]>("/api/v1/storage/projects"),
  storageAge: () => req<StorageAge>("/api/v1/storage/age"),
  storageRetention: () => req<RetentionResponse>("/api/v1/storage/retention"),
  saveRetention: (input: RetentionSettings) =>
    req<RetentionResponse>("/api/v1/storage/retention", {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  previewRetention: (settings: RetentionSettings, projectId?: number) =>
    req<Record<string, number>>("/api/v1/storage/retention/preview", {
      method: "POST",
      body: JSON.stringify(projectId ? { settings, projectId } : { settings }),
    }),
  runRetention: () =>
    req<CleanupStatus>("/api/v1/storage/retention/run", {
      method: "POST",
      body: "{}",
    }),
  cleanupStatus: () => req<CleanupStatus>("/api/v1/storage/cleanup/status"),
  compaction: () => req<CompactionInfo>("/api/v1/storage/compaction"),
  compact: () =>
    req<CleanupStatus>("/api/v1/storage/compaction", {
      method: "POST",
      body: "{}",
    }),

  rules: (projectId?: number | null) => {
    const qs = projectId === undefined ? "" : `?project_id=${projectId === null ? "null" : projectId}`;
    return req<AlertRule[]>(`/api/v1/rules${qs}`);
  },
  createRule: (input: AlertRuleInput) =>
    req<AlertRule>("/api/v1/rules", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  updateRule: (id: number, input: AlertRuleInput) =>
    req<AlertRule>(`/api/v1/rules/${id}`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  deleteRule: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/rules/${id}`, { method: "DELETE" }),

  apiKeys: () => req<APIKey[]>("/api/v1/api-keys"),
  createAPIKey: (input: {
    name: string;
    projectId?: number | null;
    scopes?: string[];
    pluginPermissions?: string[];
    expiresAt?: string;
  }) =>
    req<APIKey>("/api/v1/api-keys", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  rotateAPIKey: (id: number) =>
    req<APIKey>(`/api/v1/api-keys/${id}/rotate`, {
      method: "POST",
      body: "{}",
    }),
  revokeAPIKey: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/api-keys/${id}/revoke`, {
      method: "POST",
      body: "{}",
    }),
  deleteAPIKey: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/api-keys/${id}`, { method: "DELETE" }),

  users: () => req<User[]>("/api/v1/users"),
  createUser: (input: { username: string; password: string; role?: string; email?: string }) =>
    req<User>("/api/v1/users", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  createSSOUser: (input: { username: string; email: string; role?: string; subject?: string }) =>
    req<User>("/api/v1/users/sso", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  deleteUser: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/users/${id}`, { method: "DELETE" }),
  setUserRole: (id: number, role: string) =>
    req<{ ok: boolean }>(`/api/v1/users/${id}/role`, {
      method: "PUT",
      body: JSON.stringify({ role }),
    }),
  setUserPassword: (id: number, password: string) =>
    req<{ ok: boolean }>(`/api/v1/users/${id}/password`, {
      method: "PUT",
      body: JSON.stringify({ password }),
    }),

  teams: () => req<Team[]>("/api/v1/teams"),
  createTeam: (input: { name: string; slug?: string }) =>
    req<Team>("/api/v1/teams", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  deleteTeam: (id: number) =>
    req<{ ok: boolean }>(`/api/v1/teams/${id}`, { method: "DELETE" }),
  addTeamMember: (teamId: number, userId: number) =>
    req<{ ok: boolean }>(`/api/v1/teams/${teamId}/members`, {
      method: "POST",
      body: JSON.stringify({ userId }),
    }),
  removeTeamMember: (teamId: number, userId: number) =>
    req<{ ok: boolean }>(`/api/v1/teams/${teamId}/members/${userId}`, {
      method: "DELETE",
    }),
  grantTeamProject: (teamId: number, projectId: number) =>
    req<{ ok: boolean }>(`/api/v1/teams/${teamId}/projects`, {
      method: "POST",
      body: JSON.stringify({ projectId }),
    }),
  revokeTeamProject: (teamId: number, projectId: number) =>
    req<{ ok: boolean }>(`/api/v1/teams/${teamId}/projects/${projectId}`, {
      method: "DELETE",
    }),

  projectAccess: (id: number | string) =>
    req<ProjectAccess>(`/api/v1/projects/${id}/access`),
  projectQuota: (id: number | string) =>
    req<ProjectQuota>(`/api/v1/projects/${id}/quota`),
  saveProjectQuota: (id: number | string, input: { hourly?: number | null; daily?: number | null }) =>
    req<ProjectQuota>(`/api/v1/projects/${id}/quota`, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  quotaDefaults: () => req<QuotaDefaults>("/api/v1/settings/quotas"),
  saveQuotaDefaults: (input: { defaultHourly: number; defaultDaily: number }) =>
    req<QuotaDefaults>("/api/v1/settings/quotas", {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  grantProjectMember: (id: number | string, userId: number) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/access/members`, {
      method: "POST",
      body: JSON.stringify({ userId }),
    }),
  revokeProjectMember: (id: number | string, userId: number) =>
    req<{ ok: boolean }>(`/api/v1/projects/${id}/access/members/${userId}`, {
      method: "DELETE",
    }),

  invitations: () => req<Invitation[]>("/api/v1/invitations"),
  createInvitation: (input: { email: string; username: string; role?: string }) =>
    req<Invitation>("/api/v1/invitations", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  revokeInvitation: (token: string) =>
    req<{ ok: boolean }>(`/api/v1/invitations/${token}`, { method: "DELETE" }),
  getInvite: (token: string) => req<InviteInfo>(`/api/v1/invite/${token}`),
  acceptInvite: (input: { token: string; username?: string; password: string }) =>
    req<{ ok: boolean; username: string }>("/api/v1/invite/accept", {
      method: "POST",
      body: JSON.stringify(input),
    }),
};

interface Point {
  label: string;
  value: number;
}

export interface DashboardData {
  range: string;
  stats: {
    totalEvents: number;
    unresolvedIssues: number;
    newIssues: number;
    affectedProjects: number;
    eventsToday: number;
    uniqueIssues: number;
    eventsDeltaPct: number;
    eventsDeltaLabel: string;
  };
  charts: {
    eventsOverTime: Point[];
    byProject: Point[];
    topExceptions: Point[];
    byEnvironment: Point[];
    newVsRecurring: { new: number; recurring: number };
    byStatus: Point[];
  };
  recentIssues: {
    id: number;
    title: string;
    level: string;
    status: string;
    projectName: string;
    environment: string;
    eventCount: number;
    lastSeen: string;
    lastSeenRelative: string;
  }[];
  hasData: boolean;
  hasProjects: boolean;
}

export interface IssuesData {
  issues: {
    id: number;
    title: string;
    culprit: string;
    level: string;
    status: string;
    projectId: number;
    projectName: string;
    environment: string;
    release: string;
    eventCount: number;
    userCount: number;
    firstSeen: string;
    lastSeen: string;
    lastSeenRelative: string;
    sparkline: number[];
  }[];
  total: number;
  page: number;
  totalPages: number;
  perPage: number;
  projects: { id: number; name: string }[];
  environments: string[];
}

export type SavedViewScope = "issues" | "logs" | "metrics";

export interface SavedView {
  id: number;
  scope: SavedViewScope;
  projectId: number;
  name: string;
  filters: Record<string, string>;
  shared: boolean;
  isDefault: boolean;
  owner: string;
  canEdit: boolean;
  createdAt: string;
  updatedAt: string;
}

interface SavedViewInput {
  scope: SavedViewScope;
  projectId?: number | null;
  name: string;
  filters?: Record<string, string>;
  shared?: boolean;
}

interface KeyValue {
  key: string;
  value: string;
}

interface IssueNote {
  id: number;
  issueId: number;
  body: string;
  createdAt: string;
}

// Sentry-compatible resolution details: inNextRelease pins a resolve to the
// issue's current release, inRelease pins it to a named release.
interface StatusDetails {
  inNextRelease: boolean;
  inRelease: string;
}

interface StatusOptions {
  mutedUntil?: string;
  mutedCount?: number;
  statusDetails?: Partial<StatusDetails>;
}

export interface IssueDetail {
  issue: {
    id: number;
    title: string;
    exceptionType: string;
    exceptionValue: string;
    culprit: string;
    level: string;
    status: string;
    mutedUntil: string | null;
    mutedUntilCount: number;
    statusDetails: StatusDetails;
    resolvedAt: string | null;
    resolvedBy: string;
    reopenedCount: number;
    eventCount: number;
    userCount: number;
    firstSeen: string;
    lastSeen: string;
    environment: string;
    release: string;
  };
  project: { id: number; name: string };
  tags: KeyValue[];
  user: { username: string; extra: KeyValue[] } | null;
  sdk: { name: string; integrations: string[] } | null;
  request: { url: string; queryParams: KeyValue[] } | null;
  contexts: { name: string; fields: KeyValue[] }[];
  breadcrumbs: {
    timestamp: string;
    type: string;
    level: string;
    message: string;
    data: Record<string, string>;
  }[];
  stacktrace: {
    file: string;
    line: number;
    col: number;
    function: string;
    module: string;
    contextLine: string;
    preContext: string[];
    postContext: string[];
    vars: KeyValue[];
    inApp: boolean;
    original: {
      source: string;
      line: number;
      column: number;
      function?: string;
      context?: string[];
    } | null;
  }[];
  stacktraceJSON?: string | null;
  exception?: unknown;
  events: { eventId: string; timestamp: string; message: string }[];
  latestEventId: string | null;
  currentEventId: string | null;
  prevEventId: string | null;
  nextEventId: string | null;
  rawEvent: Record<string, unknown> | null;
  notes: IssueNote[];
  links: IssueLink[];
  traceId: string;
  traceURL: string;
}

interface ProjectListStats {
  trend: number[];
  events: { current: number; previous: number };
  new_issues: { current: number; previous: number };
  open_issues: number;
  fatal_issues: number;
  total_events: number;
}

export interface ProjectsPage {
  items: ProjectListItem[];
  total_count: number;
  total_pages: number;
  page: number;
  per_page: number;
}

export interface ProjectListItem {
  id: number;
  name: string;
  slug: string;
  platform?: string;
  createdAt?: string;
  stats?: ProjectListStats;
  defaultEnvironment: string;
  enabled: boolean;
  retentionDays: number;
  autoResolveAfterSeconds: number;
  logo: string;
  platformLabel: string;
  events7d: number;
  unresolved: number;
}

export interface ProjectDetail {
  project: {
    id: number;
    name: string;
    slug: string;
    defaultEnvironment: string;
    enabled: boolean;
    retentionDays: number;
    autoResolveAfterSeconds: number;
    platform: string;
    logo: string;
    createdAt: string;
  };
  dsn: string;
  stats: { events7d: number; unresolved: number };
  environments: string[];
  platformLabel: string;
  platformInstall: string;
  platformSnippet: string;
  platforms: Platform[];
}

export interface Platform {
  id: string;
  label: string;
  language: string;
}

export interface ProjectOverview {
  period: string;
  events: number;
  newIssues: number;
  openIssues: number;
  volumeBySeverity: { bucket: string; counts: Record<string, number> }[];
  topIssues: {
    id: number;
    title: string;
    level: string;
    status: string;
    eventCount: number;
    lastSeen: string;
    lastSeenRelative: string;
  }[];
}

export interface ReleaseHealth {
  release: string;
  events: number;
  issues: number;
  sessions: number;
  users: number;
  transactions: number;
  crashFreeSessions: number;
  crashFreeUsers: number;
  firstSeen: string;
  lastSeen: string;
}

export interface ReleaseDetail {
  release: string;
  summary: ReleaseHealth;
  windowStart: string;
  windowEnd: string | null;
  environments: { environment: string; events: number; sessions: number }[];
  newIssues: {
    id: number;
    title: string;
    level: string;
    status: string;
    eventCount: number;
    firstSeen: string;
    firstSeenRelative: string;
    lastSeenRelative: string;
    environment: string;
  }[];
}

export interface SessionSummary {
  period: string;
  summary: {
    totalSessions: number;
    users: number;
    crashFreeSessions: number;
    crashFreeUsers: number;
  };
  timeseries: { bucket: string; healthy: number; crashed: number }[];
}

export interface SourceMapMeta {
  id: number;
  release: string;
  bundleUrl: string;
  sizeBytes: number;
  storedSizeBytes?: number;
  createdAt: string;
  lastUsedAt?: string;
}

export interface ForgeTemplate {
  labels: string[];
  titlePrefix: string;
  footer: string;
  /** Splat username -> GitHub/forge login. */
  assigneeMap: Record<string, string>;
}

export interface SettingsData {
  traceURLTemplate: string;
  forgeTemplate: ForgeTemplate;
}

export interface MCPSettings {
  enabled: boolean;
  endpoint: string;
}

interface MCPProjectScope {
  projectId: number;
  scopes: string[];
}

export interface MCPConnection {
  id: number;
  name: string;
  prefix: string;
  scopes: string[];
  projectIds?: number[] | null;
  projectScopes?: MCPProjectScope[] | null;
  projectId?: number | null;
  createdAt: string;
  lastUsedAt?: string;
  token?: string;
}

export interface MCPConnections extends MCPSettings {
  connections: MCPConnection[];
}

interface MCPConnectionInput {
  name: string;
  scopes: string[];
  projectId?: number | null;
  projectIds?: number[] | null;
  projectScopes?: MCPProjectScope[] | null;
}

export interface StorageUsage {
  driver: string;
  sizeBytes: number;
  tables: { name: string; rows: number }[];
}

export interface AlertRule {
  id: number;
  name: string;
  projectId: number | null;
  environment: string;
  notifyNewIssue: boolean;
  notifyThreshold: number;
  notifyReopened: boolean;
  notifyNewEvent: boolean;
  cooldownSeconds: number;
  integrations: RuleIntegration[];
}

interface RuleIntegration {
  integrationId: number;
  provider: string;
  integrationName: string;
  isEnabled: boolean;
  routingOverride: RoutingOverride;
}

export interface RoutingOverride {
  chat_id?: string;
  url?: string;
  to?: string[];
  extra_headers?: Record<string, string>;
}

export interface AlertRuleInput {
  name: string;
  projectId?: number | null;
  environment?: string;
  notifyNewIssue?: boolean;
  notifyThreshold?: number;
  notifyReopened?: boolean;
  notifyNewEvent?: boolean;
  cooldownSeconds?: number;
  integrations?: { integrationId: number; routingOverride?: RoutingOverride }[];
}

export interface Integration {
  id: number;
  name: string;
  provider: string;
  enabled: boolean;
  credentials: Record<string, unknown>;
  failureCount: number;
  lastFailure: string;
}

export interface IntegrationInput {
  name: string;
  provider: string;
  enabled: boolean;
  credentials: Record<string, unknown>;
}

export interface APIKey {
  id: number;
  name: string;
  prefix: string;
  projectId: number | null;
  scopes: string[];
  pluginPermissions: string[];
  createdBy: number | null;
  createdByName?: string;
  createdByPrefix?: string;
  expiresAt: string;
  revoked: boolean;
  lastUsedAt: string;
  createdAt: string;
  secret?: string;
}

export interface User {
  id: number;
  username: string;
  role: string;
  createdAt: string;
  totpEnabled: boolean;
  email: string;
  sso: boolean;
  lastLogin: string;
  isPrimary: boolean;
  passkeyCount: number;
  passwordless: boolean;
}

export interface Invitation {
  token: string;
  email: string;
  username: string;
  role: string;
  status: string;
  expiresAt: string;
  createdAt: string;
  acceptedAt?: string;
  invitedBy?: number;
}

export interface InviteInfo {
  email: string;
  username: string;
  role: string;
  expiresAt: string;
}

interface RetentionWindows {
  events_days: number | null;
  transactions_days: number | null;
  logs_days: number | null;
  source_maps_days: number | null;
  check_ins_days: number | null;
  metrics_days: number | null;
}

export interface RetentionSettings {
  defaults: RetentionWindows;
  overrides: { project_id: number; events_days: number | null; transactions_days: number | null; logs_days: number | null; source_maps_days: number | null; check_ins_days: number | null; metrics_days: number | null }[];
}

interface RetentionRun {
  started_at: string;
  finished_at?: string;
  status: string;
  removed?: Record<string, number>;
  error?: string;
}

export interface RetentionResponse {
  settings: RetentionSettings;
  next_run_at?: string;
  last_run?: RetentionRun;
}

export interface StorageSummary {
  bytes: number;
  events_rows: number;
  transactions_rows: number;
  logs_rows: number;
  metrics_rows: number;
  source_maps: { file_count: number; total_bytes: number };
  frees_estimate: number;
}

export interface ProjectStorage {
  id: number;
  name: string;
  bytes: number;
  events_bytes: number;
  transactions_bytes: number;
  logs_bytes: number;
  events_count: number;
  transactions_count: number;
  logs_count: number;
  metrics_count: number;
  share: number;
  custom: boolean;
}

export interface StorageAge {
  bounds: number[];
  buckets: { events: number; transactions: number; logs: number; metrics?: number }[];
}

export interface CleanupStatus {
  state: string;
  kind: string;
  started_at?: string;
  removed?: Record<string, number>;
  error?: string;
}

export interface CompactionInfo {
  needed: boolean;
  autoVacuum?: number;
  freeBytes?: number;
  sizeBytes?: number;
  reason?: string;
}

export interface MeResponse {
  authenticated: boolean;
  username?: string;
  role?: string;
  totpEnabled?: boolean;
  totpRequired?: boolean;
  passwordless?: boolean;
  // null means "follow the viewer's language/locale".
  clock24h?: boolean | null;
}

interface LoginResponse {
  ok?: boolean;
  twoFactorRequired?: boolean;
  enrollRequired?: boolean;
  challenge?: string;
}

export interface PasskeyConfig {
  enabled: boolean;
  rpId: string;
}

// The browser needs base64url strings converted to ArrayBuffers before it
// can pass these options to navigator.credentials; see webauthn.ts.
export interface WebAuthnDescriptorJSON {
  type: PublicKeyCredentialType;
  id: string;
  transports?: AuthenticatorTransport[];
}

export interface WebAuthnCreationOptionsJSON {
  rp: { id: string; name: string };
  user: { id: string; name: string; displayName: string };
  challenge: string;
  pubKeyCredParams: PublicKeyCredentialParameters[];
  timeout?: number;
  excludeCredentials?: WebAuthnDescriptorJSON[];
  authenticatorSelection?: AuthenticatorSelectionCriteria;
  attestation?: AttestationConveyancePreference;
}

export interface WebAuthnRequestOptionsJSON {
  challenge: string;
  rpId?: string;
  timeout?: number;
  userVerification?: UserVerificationRequirement;
  allowCredentials?: WebAuthnDescriptorJSON[];
  hints?: string[];
}

interface PasskeyRegisterBegin {
  publicKey: WebAuthnCreationOptionsJSON;
  ceremony: string;
}

export interface PasskeyLoginBegin {
  publicKey: WebAuthnRequestOptionsJSON;
  mediation?: string;
  ceremony: string;
}

export interface PasskeyRecord {
  id: number;
  name: string;
  credentialId: string;
  createdAt: string;
  lastUsedAt: string;
}

export interface PasskeyStatus {
  enabled: boolean;
  rpId: string;
  passkeys: PasskeyRecord[];
  passwordless: boolean;
  recoveryCodesRemaining: number;
}

export interface TwoFAStatus {
  enabled: boolean;
  required: boolean;
  recoveryCodesRemaining: number;
}

export interface TwoFABegin {
  otpauthUrl: string;
  qrDataUri: string;
  secret: string;
}

export interface SecurityPolicy {
  require2fa: boolean;
}

export interface SSOConfig {
  enabled: boolean;
  name: string;
  issuer: string;
  passwordLoginDisabled: boolean;
  autoProvision?: boolean;
  groupProjects?: { group: string; projects: string[] }[];
}

export interface SSOSettings {
  enabled: boolean;
  name: string;
  issuer: string;
  passwordLoginDisabled: boolean;
  autoProvision?: boolean;
  groupProjects?: { group: string; projects: string[] }[];
}

export interface AuditLogEntry {
  id: number;
  createdAt: string;
  actorUserId: number;
  actorUsername: string;
  action: string;
  entityType: string;
  entityId: string;
  detail: string;
  ip: string;
}

interface AuditLogData {
  entries: AuditLogEntry[];
  total: number;
}

export interface Team {
  id: number;
  name: string;
  slug: string;
  createdAt: string;
  memberIds: number[];
  projectIds: number[];
}

export interface ProjectAccess {
  memberIds: number[];
  teams: { id: number; name: string; slug: string }[];
}

export interface ProjectQuota {
  projectId: number;
  hourly: number;
  daily: number;
  hourlyOverride: number | null;
  dailyOverride: number | null;
  usedHour: number;
  usedDay: number;
  breachedHour: boolean;
  breachedDay: boolean;
}

export interface QuotaDefaults {
  defaultHourly: number;
  defaultDaily: number;
}

export interface LogEntry {
  id: number;
  timestamp: string;
  level: string;
  message: string;
  traceId: string;
  spanId: string;
  release: string;
  environment: string;
  attributes: Record<string, unknown>;
}

export interface TraceTransaction {
  id: number;
  eventId: string;
  name: string;
  traceId: string;
  spanId: string;
  status: string;
  platform: string;
  release: string;
  environment: string;
  start: string;
  end: string;
  durationMs: number;
  spanCount: number;
}

interface TraceSpan {
  id: number;
  traceId: string;
  spanId: string;
  parentSpanId: string;
  op: string;
  description: string;
  status: string;
  start: string;
  end: string;
  durationMs: number;
}

export interface TraceDetail {
  traceId: string;
  transactions: TraceTransaction[];
  spans: TraceSpan[];
  logs: LogEntry[];
  metrics?: MetricSample[];
}

// --- application metrics (trace_metric) ---

export type MetricType = "counter" | "gauge" | "distribution";

export interface MetricSummary {
  name: string;
  type: MetricType;
  unit: string;
  count: number;
  lastSeen: string;
  lastValue: number | null;
  sparkline: number[];
}

export interface MetricsWindowStats {
  metrics: number;
  samples: number;
  samplesPerMinute: number;
  lastSeen: string | null;
}

export interface MetricsOverview {
  period: string;
  intervalSeconds: number;
  current: MetricsWindowStats;
  previous: MetricsWindowStats;
  series: { bucket: string; counter: number; gauge: number; distribution: number }[];
  trends: { name: string; type: MetricType; unit: string; counts: number[] }[];
  trendsTruncated: boolean;
  environments: string[];
}

export interface MetricPoint {
  bucket: string;
  value: number | null;
}

export interface MetricSeries {
  aggregate: string;
  group: string | null;
  points: MetricPoint[];
}

export interface MetricTimeseries {
  period: string;
  name: string;
  type: MetricType;
  unit: string;
  anyUnit: boolean;
  intervalSeconds: number;
  buckets: string[];
  series: MetricSeries[];
  sampled: boolean;
  groupTruncated: boolean;
}

export interface MetricAggregateRow {
  group: string | null;
  values: Record<string, number | null>;
}

export interface MetricAggregates {
  rows: MetricAggregateRow[];
  sampled: boolean;
}

export interface MetricSample {
  id: number;
  projectId: number;
  name: string;
  type: MetricType;
  unit: string;
  value: number;
  weight: number;
  traceId: string;
  spanId: string;
  environment: string;
  release: string;
  attributes: Record<string, unknown>;
  timestamp: string;
}

export type MetricSampleList = CappedList<MetricSample>;

export interface MetricTraceError {
  eventId: string;
  issueId: number;
  title: string;
  level: string;
  environment: string;
  timestamp: string;
}

export interface MetricSampleDetail {
  sample: MetricSample;
  trace: {
    traceId: string;
    errors: MetricTraceError[];
    errorCount?: number;
    errorCountCapped?: boolean;
    logs: LogEntry[];
    logCount?: number;
    transactions: TraceTransaction[];
    spans: TraceSpan[];
    spanCount?: number;
    metrics: MetricSample[];
    metricCount?: number;
  };
}

export interface MetricMonitor {
  id: number;
  projectId: number;
  name: string;
  metricName: string;
  metricType: MetricType;
  unit: string;
  anyUnit: boolean;
  aggregate: string;
  query: string;
  environment: string;
  groupBy: string;
  windowMinutes: number;
  comparison: "above" | "below";
  threshold: number;
  status: "ok" | "alerting";
  lastValue: number | null;
  lastEvaluatedAt: string | null;
  issueId: number;
  createdAt: string;
  updatedAt: string;
}

export interface MetricMonitorInput {
  name: string;
  metricName: string;
  metricType: MetricType;
  unit: string;
  anyUnit: boolean;
  aggregate: string;
  query: string;
  environment: string;
  groupBy: string;
  windowMinutes: number;
  comparison: "above" | "below";
  threshold: number;
}

export interface MetricQueryParams {
  period?: string;
  environment?: string;
  name?: string;
  type?: MetricType | string;
  unit?: string;
  anyUnit?: boolean;
  aggregate?: string | string[];
  groupBy?: string;
  attributes?: string;
  sort?: string;
  limit?: number;
  offset?: number;
}

// A paged trace list. total_count stops at 1000; when total_capped is true
// it is a lower bound, so callers must page until a short page arrives
// instead of treating it as an exact total.
export interface CappedList<T> {
  items: T[];
  total_count: number;
  total_capped: boolean;
}

export interface LatencySummary {
  period: string;
  environments?: string[];
  kind?: string;
  count: number;
  p50: number;
  p75: number;
  p95: number;
  p99: number;
  sampled: boolean;
  byName: { name: string; count: number; p50: number; p95: number }[];
  nameTruncated: boolean;
}

export interface PerformanceSummary {
  period: string;
  environments?: string[];
  kind?: string;
  count: number;
  failures: number;
  failureRate: number;
  byName: { name: string; count: number; failures: number; failureRate: number }[];
  timeseries: { bucket: string; count: number; failures: number }[];
  slowestQueries?: QueryStat[];
  previous: { count: number; failures: number; failureRate: number };
}

// One normalized DB statement. Literal values are replaced by placeholders,
// so every execution of the same statement shares a hash.
export interface QueryStat {
  hash: string;
  shape: string;
  runs: number;
  totalMs: number;
  avgMs: number;
  slowestMs: number;
  lastSeen: string;
}

interface QueryTrendPoint {
  bucket: string;
  runs: number;
  totalMs: number;
  slowestMs: number;
}

interface QueryEndpointStat {
  endpoint: string;
  runs: number;
  totalMs: number;
  avgMs: number;
}

interface SlowQueryCall {
  traceId: string;
  transactionId: number;
  endpoint: string;
  description: string;
  start: string;
  durationMs: number;
}

export interface QueryDetailView {
  hash: string;
  shape: string;
  runs: number;
  totalMs: number;
  avgMs: number;
  slowestMs: number;
  trend: QueryTrendPoint[];
  endpoints: QueryEndpointStat[];
  slowestCalls: SlowQueryCall[];
}

interface EndpointTime {
  name: string;
  count: number;
  totalMs: number;
  dbMs: number;
  httpMs: number;
  appMs: number;
  avgMs: number;
  avgDbMs: number;
  avgHttpMs: number;
  avgAppMs: number;
}

export interface EndpointTimesSummary {
  period: string;
  items: EndpointTime[];
  sampled: boolean;
}

export interface WebVitalsSummary {
  period: string;
  count: number;
  lcpP75: number;
  inpP75: number;
  clsP75: number;
  fcpP75: number;
  ttfbP75: number;
}

export interface FeedbackItem {
  id: number;
  eventId: string;
  name: string;
  email: string;
  message: string;
  url: string;
  environment: string;
  createdAt: string;
  associatedIssueId: number;
}

interface NPlusOneEntry {
  transactionId: number;
  transactionName: string;
  traceId: string;
  op: string;
  description: string;
  count: number;
}

export interface ForwardingConfig {
  hasDsn: boolean;
  endpoint: string;
}

export interface RepoConfig {
  provider: string;
  baseUrl: string;
  effectiveBaseUrl: string;
  owner: string;
  repo: string;
  branch: string;
  slug: string;
  hasToken: boolean;
  updatedAt: string;
  /** Per-project overrides; blank prefix/footer inherit the instance values. */
  labels: string[];
  titlePrefix: string;
  footer: string;
}

export interface IssueLink {
  id: number;
  issueId: number;
  provider: string;
  repo: string;
  number: number;
  url: string;
  title: string;
  createdAt: string;
}

export interface CronInput {
  slug: string;
  name: string;
  scheduleType: string;
  scheduleValue: string;
  timezone: string;
  checkinMargin: number;
  maxRuntime: number;
  failureTolerance: number;
  recoveryTolerance: number;
}

interface CronEnvironment {
  environment: string;
  status: string;
  expectedAt: string;
  nextRunAt: string;
  lastCheckinAt: string;
  failures: number;
  issueId: number;
}

export interface CronMonitor {
  id: number;
  projectId: number;
  slug: string;
  name: string;
  scheduleType: string;
  scheduleValue: string;
  timezone: string;
  checkinMargin: number;
  maxRuntime: number;
  failureTolerance: number;
  recoveryTolerance: number;
  mutedUntil: string;
  createdAt: string;
  updatedAt: string;
  nextRunAt: string;
  environments: CronEnvironment[];
}

export interface CronCheckIn {
  id: number;
  environment: string;
  checkInId: string;
  status: string;
  durationSec: number;
  receivedAt: string;
  release: string;
}
