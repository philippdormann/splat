<script lang="ts">
  import { onMount } from "svelte";
  import {
    api,
    type CappedList,
    type EndpointTimesSummary,
    type LatencySummary,
    type PerformanceSummary,
    type QueryDetailView,
    type QueryStat,
  } from "$lib/api";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import * as Empty from "$lib/components/ui/empty/index.js";
  import * as Tabs from "$lib/components/ui/tabs/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import TablePagination from "$lib/components/TablePagination.svelte";
  import { TriangleAlert, Activity, Database, Timer, ArrowLeft } from "lucide-svelte";
  import { loadPersisted, savePersisted, isStringIn } from "$lib/persisted";
  import { queryParam, replaceQuery } from "$lib/urlquery";
  import { normalizePerformancePeriod } from "$lib/period";
  import { formatDuration as fmtDuration } from "$lib/time";
  import { deltaTone, formatDelta, segmentPercent, toneClass } from "$lib/performance";

  export let projectId: string;
  export let navigate: (path: string) => void;

  const periods = [
    { value: "1d", label: "1D" },
    { value: "7d", label: "7D" },
    { value: "30d", label: "30D" },
    { value: "90d", label: "Last 90 days" },
  ];
  const sorts = [
    { value: "total", label: "Total time" },
    { value: "runs", label: "Runs" },
    { value: "avg", label: "Average" },
    { value: "slowest", label: "Slowest run" },
  ];
  const views = ["overview", "queries"] as const;
  const perPage = 25;

  let view: string = queryParam(window.location.search, "view") ??
    loadPersisted<string>("splat.projectPerformance.view", "overview", isStringIn(views));
  if (!isStringIn(views)(view)) view = "overview";
  $: savePersisted("splat.projectPerformance.view", view);
  $: replaceQuery({ view: view === "overview" ? null : view });

  let period = normalizePerformancePeriod(
    queryParam(window.location.search, "period") ??
      loadPersisted<string>("splat.projectPerformance.period", "90d"),
  );
  $: savePersisted("splat.projectPerformance.period", period);
  $: replaceQuery({ period });

  let sort = "total";
  let order: string = loadPersisted<string>("splat.projectPerformance.order", "desc", isStringIn(["asc", "desc"]));
  $: savePersisted("splat.projectPerformance.order", order);
  let kind: string = loadPersisted<string>("splat.projectPerformance.kind", "all", isStringIn(["all", "web", "jobs"]));
  $: savePersisted("splat.projectPerformance.kind", kind);
  // Draft text commits on change (blur/Enter), so typing does not reload
  // on every keystroke. Comma-separated environments narrow every figure.
  let envDraft = queryParam(window.location.search, "environment") ?? "";
  let envApplied = envDraft;
  $: replaceQuery({ environment: envApplied || null, kind: kind === "all" ? null : kind, order: order === "desc" ? null : order });

  function perfParams() {
    return {
      environment: envApplied.trim() || undefined,
      kind: kind === "all" ? undefined : kind,
      order,
    };
  }

  let page = 1;
  let perf: PerformanceSummary | null = null;
  let latency: LatencySummary | null = null;
  let endpoints: EndpointTimesSummary | null = null;
  let queries: CappedList<QueryStat> | null = null;
  let detail: QueryDetailView | null = null;
  let detailHash = "";
  let detailError = "";
  let error = "";
  let loadedOverview = "";
  let loadedQueries = "";

  async function loadOverview() {
    error = "";
    try {
      const opts = perfParams();
      const [p, l, e] = await Promise.all([
        api.projectPerformance(projectId, period, opts),
        api.projectLatency(projectId, period, opts),
        api.projectEndpointTimes(projectId, period, opts),
      ]);
      perf = p;
      latency = l;
      endpoints = e;
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load performance data.";
    }
  }

  async function loadQueries(next: number) {
    error = "";
    try {
      queries = await api.projectQueries(projectId, {
        period, sort, order, limit: perPage, offset: (next - 1) * perPage,
      });
      page = next;
      detail = null;
      detailHash = "";
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load queries.";
    }
  }

  async function openQuery(hash: string) {
    detailHash = hash;
    detailError = "";
    detail = null;
    try {
      detail = await api.projectQuery(projectId, hash, period);
    } catch (e) {
      detailError = e instanceof Error ? e.message : "Failed to load query detail.";
    }
  }

  function closeQuery() {
    detail = null;
    detailHash = "";
  }

  function openTrace(traceId: string) {
    if (traceId) navigate(`/projects/${projectId}/traces/${encodeURIComponent(traceId)}`);
  }

  function trendMax(): number {
    let max = 0;
    for (const p of detail?.trend ?? []) if (p.totalMs > max) max = p.totalMs;
    return max;
  }

  function trendWidth(totalMs: number, max: number): string {
    const pct = max > 0 ? Math.max(2, (totalMs / max) * 100) : 2;
    return `${Math.min(100, pct)}%`;
  }

  $: totalPages = queries
    ? queries.total_capped
      ? page + (queries.items.length === perPage ? 1 : 0)
      : Math.max(1, Math.ceil(queries.total_count / perPage))
    : 1;

  onMount(() => {
    if (view === "overview") void loadOverview();
    else void loadQueries(1);
  });

  $: overviewKey = `${period}|${kind}|${envApplied}|${order}`;
  $: if (view === "overview" && loadedOverview !== overviewKey) {
    loadedOverview = overviewKey;
    void loadOverview();
  }
  $: queriesKey = `${period}|${sort}|${order}`;
  $: if (view === "queries" && loadedQueries !== queriesKey) {
    loadedQueries = queriesKey;
    void loadQueries(1);
  }
</script>

<div class="space-y-4">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <p class="text-sm font-semibold">Performance</p>
    <Tabs.Root bind:value={view}>
      <Tabs.List aria-label="Performance section">
        <Tabs.Trigger value="overview">Overview</Tabs.Trigger>
        <Tabs.Trigger value="queries">Queries</Tabs.Trigger>
      </Tabs.List>
    </Tabs.Root>
    <Tabs.Root bind:value={period}>
      <Tabs.List aria-label="Period">
        {#each periods as p}
          <Tabs.Trigger value={p.value}>{p.label}</Tabs.Trigger>
        {/each}
      </Tabs.List>
    </Tabs.Root>
  </div>
  <div class="flex flex-wrap items-center gap-3">
    <Tabs.Root bind:value={kind}>
      <Tabs.List aria-label="Transaction kind">
        <Tabs.Trigger value="all">All</Tabs.Trigger>
        <Tabs.Trigger value="web">Web</Tabs.Trigger>
        <Tabs.Trigger value="jobs">Jobs</Tabs.Trigger>
      </Tabs.List>
    </Tabs.Root>
    <label class="flex items-center gap-2 text-xs">
      Environments
      <input
        class="h-8 w-44 rounded-md border border-input bg-background px-2 text-xs"
        placeholder="production, staging"
        bind:value={envDraft}
        on:change={() => (envApplied = envDraft)}
        aria-label="Environments to include, comma-separated"
      />
    </label>
    <label class="flex items-center gap-2 text-xs">
      Sort
      <select class="h-8 rounded-md border border-input bg-background px-2 text-xs" bind:value={order} aria-label="Sort direction">
        <option value="desc">Descending</option>
        <option value="asc">Ascending</option>
      </select>
    </label>
  </div>
  {#if kind !== "all" || envApplied}
    <p class="text-xs text-muted-foreground">
      Figures narrowed to {kind !== "all" ? (kind === "web" ? "web requests (http.server)" : "background jobs (queue.*)") : "all kinds"}
      {#if envApplied}in {envApplied}{/if}. Query shapes are project-wide and ignore this narrowing.
    </p>
  {/if}

  {#if error}
    <Alert.Root variant="destructive">
      <TriangleAlert />
      <Alert.Title>Couldn't load performance data</Alert.Title>
      <Alert.Description>{error}</Alert.Description>
    </Alert.Root>
  {/if}

  {#if view === "overview"}
    {#if !perf || !latency || !endpoints}
      <div class="grid gap-4 lg:grid-cols-2" role="status" aria-label="Loading performance">
        <Card.Root><Card.Content class="pt-6"><Skeleton class="h-28 w-full" /></Card.Content></Card.Root>
        <Card.Root><Card.Content class="pt-6"><Skeleton class="h-28 w-full" /></Card.Content></Card.Root>
        <Card.Root><Card.Content class="pt-6"><Skeleton class="h-48 w-full" /></Card.Content></Card.Root>
        <Card.Root><Card.Content class="pt-6"><Skeleton class="h-48 w-full" /></Card.Content></Card.Root>
      </div>
    {:else}
      <div class="grid gap-4 lg:grid-cols-2">
        <Card.Root class="gap-0">
          <Card.Header>
            <div class="flex items-center gap-2">
              <Activity class="text-muted-foreground size-4" />
              <Card.Title class="text-sm">Throughput &amp; reliability</Card.Title>
            </div>
            <Card.Description>From stored sampled transactions, compared with the previous {period} window.</Card.Description>
          </Card.Header>
          <Card.Content>
            {#if perf.count === 0}
              <p class="py-6 text-center text-sm text-muted-foreground">No transaction data in this window.</p>
            {:else}
              <div class="flex flex-wrap items-baseline gap-x-8 gap-y-2">
                <div>
                  <p class="text-3xl font-semibold tracking-tight tabular-nums">{perf.count.toLocaleString()}</p>
                  <p class="text-muted-foreground text-xs">transactions <span class={toneClass(deltaTone(perf.count, perf.previous?.count ?? 0, false))}>{formatDelta(perf.count, perf.previous?.count ?? 0)}</span></p>
                </div>
                <div>
                  <p class="text-3xl font-semibold tracking-tight tabular-nums">{(perf.failureRate * 100).toFixed(1)}%</p>
                  <p class="text-muted-foreground text-xs">failure rate <span class={toneClass(deltaTone(perf.failureRate, perf.previous?.failureRate ?? 0))}>{formatDelta(perf.failureRate * 100, (perf.previous?.failureRate ?? 0) * 100)}</span></p>
                </div>
              </div>
              {#if perf.byName.length}
                <div class="mt-3 divide-y divide-border border-t border-border">
                  {#each perf.byName.slice(0, 8) as row}
                    <div class="flex items-center justify-between gap-3 py-1.5 text-xs">
                      <span class="min-w-0 truncate font-medium">{row.name || "(unlabeled transaction)"}</span>
                      <span class="shrink-0 tabular-nums text-muted-foreground">{row.count.toLocaleString()} · {(row.failureRate * 100).toFixed(1)}% failed</span>
                    </div>
                  {/each}
                </div>
              {/if}
            {/if}
          </Card.Content>
        </Card.Root>

        <Card.Root class="gap-0">
          <Card.Header>
            <div class="flex items-center gap-2">
              <Timer class="text-muted-foreground size-4" />
              <Card.Title class="text-sm">Latency</Card.Title>
            </div>
            <Card.Description>Percentiles of stored sampled transactions in this window.</Card.Description>
          </Card.Header>
          <Card.Content>
            {#if latency.count === 0}
              <p class="py-6 text-center text-sm text-muted-foreground">No transaction data in this window.</p>
            {:else}
              <div class="flex flex-wrap items-baseline gap-x-8 gap-y-2">
                <div><p class="text-3xl font-semibold tracking-tight tabular-nums">{fmtDuration(latency.p50)}</p><p class="text-muted-foreground text-xs">p50</p></div>
                <div><p class="text-xl font-semibold tabular-nums">{fmtDuration(latency.p95)}</p><p class="text-muted-foreground text-xs">p95</p></div>
                <div><p class="text-xl font-semibold tabular-nums">{fmtDuration(latency.p99)}</p><p class="text-muted-foreground text-xs">p99</p></div>
              </div>
              <p class="mt-1 text-xs text-muted-foreground">{latency.count.toLocaleString()} sampled transactions{#if latency.sampled} · recent 10,000{/if}</p>
              {#if latency.byName.length}
                <div class="mt-3 divide-y divide-border border-t border-border">
                  {#each latency.byName as row}
                    <div class="flex items-center justify-between gap-3 py-1.5 text-xs">
                      <span class="min-w-0 truncate font-medium">{row.name || "(unlabeled transaction)"}</span>
                      <span class="shrink-0 tabular-nums text-muted-foreground">{row.count.toLocaleString()} · p50 {fmtDuration(row.p50)} · p95 {fmtDuration(row.p95)}</span>
                    </div>
                  {/each}
                </div>
              {/if}
            {/if}
          </Card.Content>
        </Card.Root>

        <Card.Root class="gap-0 lg:col-span-2">
          <Card.Header>
            <div class="flex items-center gap-2">
              <Database class="text-muted-foreground size-4" />
              <Card.Title class="text-sm">Endpoint time breakdown</Card.Title>
            </div>
            <Card.Description>Average time per transaction: database calls, outgoing HTTP calls, and the rest. Overlapping spans count once.</Card.Description>
          </Card.Header>
          <Card.Content>
            {#if endpoints.items.length === 0}
              <p class="py-6 text-center text-sm text-muted-foreground">No transactions in this window.</p>
            {:else}
              <div class="divide-y divide-border">
                {#each endpoints.items as e}
                  <div class="flex flex-wrap items-center gap-x-4 gap-y-2 py-2 text-xs">
                    <span class="min-w-0 flex-1 truncate font-medium">{e.name}</span>
                    <span class="w-32 shrink-0 tabular-nums text-muted-foreground">{fmtDuration(e.avgMs)} avg · {e.count.toLocaleString()}×</span>
                    <div class="flex h-2.5 w-full min-w-48 shrink-0 overflow-hidden rounded-full bg-muted" aria-label={`DB ${fmtDuration(e.avgDbMs)}, HTTP ${fmtDuration(e.avgHttpMs)}, app ${fmtDuration(e.avgAppMs)}`}>
                      <div class="bg-blue-500" style={`width: ${segmentPercent(e.avgDbMs, e.avgMs)}%`}></div>
                      <div class="bg-purple-500" style={`width: ${segmentPercent(e.avgHttpMs, e.avgMs)}%`}></div>
                      <div class="bg-gray-400" style={`width: ${segmentPercent(e.avgAppMs, e.avgMs)}%`}></div>
                    </div>
                  </div>
                {/each}
              </div>
              <div class="mt-3 flex flex-wrap gap-4 text-xs text-muted-foreground">
                <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-blue-500"></span> DB {fmtDuration(endpoints.items.reduce((s, e) => s + e.avgDbMs, 0) / endpoints.items.length)}</span>
                <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-purple-500"></span> Outgoing HTTP {fmtDuration(endpoints.items.reduce((s, e) => s + e.avgHttpMs, 0) / endpoints.items.length)}</span>
                <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-gray-400"></span> App code {fmtDuration(endpoints.items.reduce((s, e) => s + e.avgAppMs, 0) / endpoints.items.length)}</span>
              </div>
              {#if endpoints.sampled}<p class="mt-2 text-xs text-muted-foreground">Sampled from the 500 most recent transactions in the window.</p>{/if}
            {/if}
          </Card.Content>
        </Card.Root>

        <Card.Root class="gap-0 lg:col-span-2">
          <Card.Header>
            <div class="flex items-center gap-2">
              <Database class="text-muted-foreground size-4" />
              <Card.Title class="text-sm">Slowest queries</Card.Title>
            </div>
            <Card.Description>By total time in this window. Project-wide: query rollups carry no environment or kind.</Card.Description>
          </Card.Header>
          <Card.Content>
            {#if !perf.slowestQueries?.length}
              <p class="py-6 text-center text-sm text-muted-foreground">No database queries in this window.</p>
            {:else}
              <div class="divide-y divide-border">
                {#each perf.slowestQueries as q}
                  <button class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 py-2 text-left text-xs hover:bg-muted" on:click={() => (view = "queries")}>
                    <span class="min-w-0 flex-1 truncate font-mono" title={q.shape}>{q.shape}</span>
                    <span class="shrink-0 tabular-nums text-muted-foreground">{q.runs.toLocaleString()} runs · {fmtDuration(q.totalMs)} total · {fmtDuration(q.avgMs)} avg · {fmtDuration(q.slowestMs)} slowest</span>
                  </button>
                {/each}
              </div>
            {/if}
          </Card.Content>
        </Card.Root>
      </div>
    {/if}
  {:else if detailHash}
    <Card.Root class="gap-0">
      <Card.Header class="flex-row items-center justify-between gap-2">
        <div class="min-w-0">
          <Card.Title class="text-sm">Query detail</Card.Title>
          <Card.Description class="font-mono break-all">{detail?.shape ?? detailHash}</Card.Description>
        </div>
        <button class="flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-muted" on:click={closeQuery}>
          <ArrowLeft class="size-3" /> Back to queries
        </button>
      </Card.Header>
      <Card.Content>
        {#if detailError}
          <Alert.Root variant="destructive"><TriangleAlert /><Alert.Title>Couldn't load query detail</Alert.Title><Alert.Description>{detailError}</Alert.Description></Alert.Root>
        {:else if !detail}
          <Skeleton class="h-32 w-full" />
        {:else}
          <div class="flex flex-wrap items-baseline gap-x-8 gap-y-2 text-sm">
            <span>{detail.runs.toLocaleString()} runs</span>
            <span>{fmtDuration(detail.totalMs)} total</span>
            <span>{fmtDuration(detail.avgMs)} avg</span>
            <span>{fmtDuration(detail.slowestMs)} slowest</span>
          </div>

          <p class="mt-4 text-xs font-semibold">Total time by day</p>
          {#if detail.trend.length === 0}
            <p class="py-2 text-xs text-muted-foreground">No data in this window.</p>
          {:else}
            <div class="mt-2 space-y-1">
              {#each detail.trend as p}
                <div class="flex items-center gap-2 text-xs">
                  <span class="w-20 shrink-0 font-mono text-muted-foreground">{p.bucket.slice(5)}</span>
                  <div class="h-2 flex-1 rounded-full bg-muted"><div class="h-2 rounded-full bg-primary" style={`width: ${trendWidth(p.totalMs, trendMax())}%`}></div></div>
                  <span class="w-32 shrink-0 text-right tabular-nums text-muted-foreground">{fmtDuration(p.totalMs)} · {p.runs}×</span>
                </div>
              {/each}
            </div>
          {/if}

          <div class="mt-4 grid gap-4 md:grid-cols-2">
            <div>
              <p class="text-xs font-semibold">Endpoints running it</p>
              {#if detail.endpoints.length === 0}
                <p class="py-2 text-xs text-muted-foreground">No endpoints in this window.</p>
              {:else}
                <div class="mt-1 divide-y divide-border">
                  {#each detail.endpoints as e}
                    <div class="flex items-center justify-between gap-2 py-1.5 text-xs">
                      <span class="min-w-0 truncate font-medium">{e.endpoint}</span>
                      <span class="shrink-0 tabular-nums text-muted-foreground">{e.runs}× · {fmtDuration(e.avgMs)} avg</span>
                    </div>
                  {/each}
                </div>
              {/if}
            </div>
            <div>
              <p class="text-xs font-semibold">Slowest calls</p>
              {#if detail.slowestCalls.length === 0}
                <p class="py-2 text-xs text-muted-foreground">No calls in this window.</p>
              {:else}
                <div class="mt-1 divide-y divide-border">
                  {#each detail.slowestCalls as c}
                    <button class="flex w-full items-center justify-between gap-2 py-1.5 text-left text-xs hover:bg-muted" on:click={() => openTrace(c.traceId)}>
                      <span class="min-w-0 truncate font-mono">{c.description || c.endpoint || c.traceId}</span>
                      <span class="shrink-0 tabular-nums text-muted-foreground">{fmtDuration(c.durationMs)}</span>
                    </button>
                  {/each}
                </div>
              {/if}
            </div>
          </div>
        {/if}
      </Card.Content>
    </Card.Root>
  {:else}
    <Card.Root class="gap-0">
      <Card.Header>
        <div class="flex flex-wrap items-center justify-between gap-3">
          <div>
            <Card.Title>Database queries</Card.Title>
            <Card.Description>Identical statements with different literal values are grouped into one shape.</Card.Description>
          </div>
          <label class="flex items-center gap-2 text-xs">
            Rank by
            <select class="h-8 rounded-md border border-input bg-background px-2 text-xs" bind:value={sort}>
              {#each sorts as s}<option value={s.value}>{s.label}</option>{/each}
            </select>
          </label>
        </div>
      </Card.Header>
      <Card.Content>
        {#if !queries}
          <div class="space-y-2" role="status" aria-label="Loading queries">
            <Skeleton class="h-12 w-full" /><Skeleton class="h-12 w-full" />
          </div>
        {:else if queries.items.length === 0}
          <Empty.Root class="border-0">
            <Empty.Header>
              <span class="bg-muted flex size-12 items-center justify-center rounded-xl">
                <Database class="text-muted-foreground size-6" />
              </span>
              <Empty.Title>No queries yet</Empty.Title>
              <Empty.Description>Enable SDK tracing to see statements grouped by shape.</Empty.Description>
            </Empty.Header>
          </Empty.Root>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border text-sm">
            {#each queries.items as q}
              <button class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left hover:bg-muted" on:click={() => void openQuery(q.hash)}>
                <span class="min-w-0 flex-1 truncate font-mono text-xs" title={q.shape}>{q.shape}</span>
                <span class="font-mono text-xs text-muted-foreground tabular-nums">{q.runs.toLocaleString()} runs · {fmtDuration(q.totalMs)} total · {fmtDuration(q.avgMs)} avg · {fmtDuration(q.slowestMs)} slowest</span>
              </button>
            {/each}
          </div>
          <TablePagination
            currentPage={page}
            {totalPages}
            totalCount={queries.total_count}
            totalCapped={queries.total_capped}
            perPage={perPage}
            noun="query"
            pluralNoun="queries"
            onPageChange={(p) => void loadQueries(p)}
          />
        {/if}
      </Card.Content>
    </Card.Root>
  {/if}
</div>
