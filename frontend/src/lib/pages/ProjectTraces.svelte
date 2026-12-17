<script lang="ts">
  import { onMount } from "svelte";
  import { api, type CappedList, type TraceTransaction } from "$lib/api";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import * as Empty from "$lib/components/ui/empty/index.js";
  import * as Tabs from "$lib/components/ui/tabs/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import TablePagination from "$lib/components/TablePagination.svelte";
  import DateTime from "$lib/components/DateTime.svelte";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import { TriangleAlert, Activity, Search, X } from "lucide-svelte";
  import { loadPersisted, savePersisted, isString, isStringIn } from "$lib/persisted";
  import { queryParam, replaceQuery } from "$lib/urlquery";
  import { normalizePerformancePeriod } from "$lib/period";
  import { formatDuration as fmtDuration } from "$lib/time";
  import { isPlainPrimaryClick } from "$lib/links";

  export let projectId: string;
  export let navigate: (path: string) => void;

  const periods = [
    { value: "1d", label: "1D" },
    { value: "7d", label: "7D" },
    { value: "30d", label: "30D" },
    { value: "90d", label: "Last 90 days" },
  ];
  const views = ["list", "1d"] as const;
  const sorts = [
    { value: "newest", label: "Newest first" },
    { value: "oldest", label: "Oldest first" },
    { value: "longest", label: "Longest first" },
    { value: "shortest", label: "Shortest first" },
    { value: "spans", label: "Most spans" },
  ];
  const durations = [
    { value: "", label: "Any duration" },
    { value: "100", label: "≥ 100 ms" },
    { value: "1000", label: "≥ 1 s" },
    { value: "5000", label: "≥ 5 s" },
    { value: "30000", label: "≥ 30 s" },
  ];

  // URL query params win over persisted prefs so filtered views are
  // shareable; everything still falls back to (and updates) persistence.
  function initial(key: string, persistedKey: string): string {
    return queryParam(window.location.search, key) ?? loadPersisted<string>(persistedKey, "", isString);
  }

  // Links and persisted views with period=all open on the 90-day window.
  let period = normalizePerformancePeriod(
    queryParam(window.location.search, "period") ??
      loadPersisted<string>("splat.projectTraces.period", "90d"),
  );
  $: savePersisted("splat.projectTraces.period", period);

  let view: string = queryParam(window.location.search, "view") ??
    loadPersisted<string>("splat.projectTraces.view", "list", isStringIn(views));
  if (!isStringIn(views)(view)) view = "list";
  $: savePersisted("splat.projectTraces.view", view);

  let q = initial("q", "splat.projectTraces.q");
  let environment = initial("environment", "splat.projectTraces.environment");
  let release = initial("release", "splat.projectTraces.release");
  let status = initial("status", "splat.projectTraces.status");
  if (!["", "ok", "failed"].includes(status)) status = "";
  let minDuration = initial("min_duration_ms", "splat.projectTraces.minDurationMs");
  if (!durations.some((d) => d.value === minDuration)) minDuration = "";
  let sort = initial("sort", "splat.projectTraces.sort");
  if (!sorts.some((s) => s.value === sort)) sort = "newest";
  $: savePersisted("splat.projectTraces.q", q);
  $: savePersisted("splat.projectTraces.environment", environment);
  $: savePersisted("splat.projectTraces.release", release);
  $: savePersisted("splat.projectTraces.status", status);
  $: savePersisted("splat.projectTraces.minDurationMs", minDuration);
  $: savePersisted("splat.projectTraces.sort", sort);
  $: replaceQuery({
    period,
    view: view === "list" ? null : view,
    q: q.trim() || null,
    environment: environment.trim() || null,
    release: release.trim() || null,
    status: status || null,
    min_duration_ms: minDuration || null,
    sort: sort === "newest" ? null : sort,
  });

  $: hasFilters = Boolean(q.trim() || environment.trim() || release.trim() || status || minDuration);

  const listPerPage = 25;
  // The 1D strip plots one bar per trace, so it reads a wider sample in
  // a single page (the API caps a page at 200) instead of paginating.
  const timelineLimit = 200;
  $: perPage = view === "1d" ? timelineLimit : listPerPage;

  let page = 1;
  let data: CappedList<TraceTransaction> | null = null;
  let error = "";
  let busy = false;
  let loadSeq = 0;
  let nplus: { period: string; items: any[] } | null = null;
  let environments: string[] = [];
  let releases: string[] = [];

  // Remember environments/releases seen in any load so the filter
  // dropdowns keep their options while a filter is active.
  function rememberFacets(items: TraceTransaction[]) {
    const envs = new Set(environments);
    const rels = new Set(releases);
    for (const t of items) {
      if (t.environment) envs.add(t.environment);
      if (t.release) rels.add(t.release);
    }
    environments = [...envs].sort();
    releases = [...rels].sort();
  }

  async function load(next: number) {
    const seq = ++loadSeq;
    busy = true;
    error = "";
    try {
      const result = await api.projectTraces(projectId, {
        limit: perPage,
        offset: (next - 1) * perPage,
        period,
        q: q.trim() || undefined,
        environment: environment.trim() || undefined,
        release: release.trim() || undefined,
        status: status || undefined,
        minDurationMs: minDuration ? Number(minDuration) : undefined,
        sort,
      });
      if (seq !== loadSeq) return; // a newer load superseded this one
      data = result;
      page = next;
      rememberFacets(result.items);
      void api.projectNPlusOne(projectId, period).then((r) => (nplus = r)).catch(() => (nplus = null));
    } catch (e) {
      if (seq !== loadSeq) return;
      error = e instanceof Error ? e.message : "Failed to load traces.";
    } finally {
      if (seq === loadSeq) busy = false;
    }
  }

  function search(e: Event) {
    e.preventDefault();
    void load(1);
  }

  function clearFilters() {
    q = "";
    environment = "";
    release = "";
    status = "";
    minDuration = "";
    sort = "newest";
    void load(1);
  }

  onMount(() => { void load(1); });
  let loadedViewKey = `${period}|${view}`;
  $: viewKey = `${period}|${view}`;
  $: if (viewKey !== loadedViewKey) {
    loadedViewKey = viewKey;
    data = null;
    void load(1);
  }

  // A capped total is a lower bound, not a page count. Offer one more page
  // while full pages keep arriving; stop when a page comes back short.
  $: totalPages = data
    ? data.total_capped
      ? page + (data.items.length === perPage ? 1 : 0)
      : Math.max(1, Math.ceil(data.total_count / perPage))
    : 1;

  // 1D timeline: every trace is one bar on a single time axis (left =
  // oldest), positioned by start time with length = duration. Bars that
  // would overlap are stacked into lanes; when lanes run out the freest
  // lane is reused, so the strip stays a bounded height.
  const laneCap = 28;
  const laneHeight = 22;
  $: timeline = (() => {
    if (!data || data.items.length === 0) return null;
    const items = [...data.items].sort(
      (a, b) => new Date(a.start).getTime() - new Date(b.start).getTime(),
    );
    let min = Infinity;
    let max = -Infinity;
    for (const t of items) {
      const s = new Date(t.start).getTime();
      const e = new Date(t.end).getTime();
      if (s < min) min = s;
      if (e > max) max = e;
    }
    if (!(max > min)) max = min + 1;
    const laneEnds: number[] = [];
    const rows = items.map((t) => {
      const s = new Date(t.start).getTime();
      const e = new Date(t.end).getTime();
      const x = ((s - min) / (max - min)) * 100;
      const w = Math.max(((e - s) / (max - min)) * 100, 0.4);
      let lane = laneEnds.findIndex((end) => end <= x);
      if (lane === -1 && laneEnds.length < laneCap) {
        lane = laneEnds.length;
        laneEnds.push(0);
      }
      if (lane === -1) {
        lane = laneEnds.indexOf(Math.min(...laneEnds));
      }
      laneEnds[lane] = x + w;
      return { trace: t, x, w, lane };
    });
    const ticks = Array.from({ length: 5 }, (_, i) => min + ((max - min) * i) / 4);
    return { rows, height: laneEnds.length * laneHeight + 20, plotHeight: laneEnds.length * laneHeight, ticks, span: max - min };
  })();

  function barFill(status: string): string {
    const s = (status || "").toLowerCase();
    if (s === "ok") return "var(--chart-2)";
    if (s === "" || s === "unknown") return "var(--chart-3)";
    return "var(--destructive)";
  }

  function tickLabel(ms: number, span: number): string {
    const d = new Date(ms);
    return span > 48 * 3600_000
      ? d.toLocaleDateString(undefined, { month: "short", day: "numeric" })
      : d.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" });
  }

  function traceHref(traceId: string): string {
    return `/projects/${projectId}/traces/${encodeURIComponent(traceId)}`;
  }

  function openTrace(ev: MouseEvent, traceId: string) {
    if (isPlainPrimaryClick(ev)) {
      ev.preventDefault();
      navigate(traceHref(traceId));
    }
  }
</script>

{#if nplus && nplus.items.length}
  <Card.Root class="gap-0 mb-4">
    <Card.Header>
      <Card.Title class="text-sm">Possible N+1 queries</Card.Title>
      <Card.Description>Span repeated 3+ times within a single transaction.</Card.Description>
    </Card.Header>
    <Card.Content>
      <div class="divide-y divide-border rounded-md border border-border text-sm">
        {#each nplus.items as e}
          <a href={traceHref(e.traceId)} class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left hover:bg-muted" on:click={(ev) => openTrace(ev, e.traceId)}>
            <span class="min-w-0 flex-1 truncate font-medium">{e.transactionName || "(unlabeled transaction)"}</span>
            <span class="font-mono text-xs text-muted-foreground">{e.op} · {e.description} × {e.count}</span>
          </a>
        {/each}
      </div>
    </Card.Content>
  </Card.Root>
{/if}

<Card.Root class="gap-0">
  <Card.Header>
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <Card.Title>Traces</Card.Title>
        <Card.Description>Recent distributed traces (transaction items). Open one for its span waterfall.</Card.Description>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <Tabs.Root bind:value={view}>
          <Tabs.List aria-label="Trace view">
            <Tabs.Trigger value="list">List</Tabs.Trigger>
            <Tabs.Trigger value="1d">Timeline</Tabs.Trigger>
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
    </div>
  </Card.Header>
  <Card.Content>
    <form on:submit={search} class="mb-3 flex flex-wrap items-end gap-2">
      <label class="flex min-w-0 flex-1 flex-col gap-1 text-xs">
        <span class="text-muted-foreground">Search name or trace ID</span>
        <Input bind:value={q} on:change={() => void load(1)} aria-label="Search by transaction name or trace ID" placeholder="e.g. GET /checkout or a trace ID…" />
      </label>
      <label class="flex flex-col gap-1 text-xs">
        <span class="text-muted-foreground">Environment</span>
        <Input list="trace-environments" bind:value={environment} on:change={() => void load(1)} aria-label="Environment filter" placeholder="All environments" class="w-40" />
        <datalist id="trace-environments">
          {#each environments as env}<option value={env}></option>{/each}
        </datalist>
      </label>
      <label class="flex flex-col gap-1 text-xs">
        <span class="text-muted-foreground">Release</span>
        <Input list="trace-releases" bind:value={release} on:change={() => void load(1)} aria-label="Release filter" placeholder="All releases" class="w-40" />
        <datalist id="trace-releases">
          {#each releases as rel}<option value={rel}></option>{/each}
        </datalist>
      </label>
      <label class="flex flex-col gap-1 text-xs">
        <span class="text-muted-foreground">Status</span>
        <select class="h-9 rounded-md border border-input bg-background px-2 text-sm shadow-sm" bind:value={status} on:change={() => void load(1)} aria-label="Status filter">
          <option value="">All statuses</option>
          <option value="ok">OK only</option>
          <option value="failed">Failed only</option>
        </select>
      </label>
      <label class="flex flex-col gap-1 text-xs">
        <span class="text-muted-foreground">Duration</span>
        <select class="h-9 rounded-md border border-input bg-background px-2 text-sm shadow-sm" bind:value={minDuration} on:change={() => void load(1)} aria-label="Minimum duration filter">
          {#each durations as d}<option value={d.value}>{d.label}</option>{/each}
        </select>
      </label>
      <label class="flex flex-col gap-1 text-xs">
        <span class="text-muted-foreground">Sort</span>
        <select class="h-9 rounded-md border border-input bg-background px-2 text-sm shadow-sm" bind:value={sort} on:change={() => void load(1)} aria-label="Sort traces">
          {#each sorts as s}<option value={s.value}>{s.label}</option>{/each}
        </select>
      </label>
      <Button type="submit" size="sm" disabled={busy}>
        <Search class="size-3.5" /> Search
      </Button>
      {#if hasFilters}
        <Button type="button" variant="ghost" size="sm" disabled={busy} on:click={clearFilters}>
          <X class="size-3.5" /> Clear filters
        </Button>
      {/if}
    </form>
    {#if error}
      <Alert.Root variant="destructive">
        <TriangleAlert />
        <Alert.Title>Couldn't load traces</Alert.Title>
        <Alert.Description>{error}</Alert.Description>
      </Alert.Root>
    {:else if data === null}
      <div class="space-y-2" role="status" aria-label="Loading traces">
        <Skeleton class="h-12 w-full" />
        <Skeleton class="h-12 w-full" />
      </div>
    {:else if data.items.length === 0}
      <Empty.Root class="border-0">
        <Empty.Header>
          <span class="bg-muted flex size-12 items-center justify-center rounded-xl">
            <Activity class="text-muted-foreground size-6" />
          </span>
          {#if hasFilters}
            <Empty.Title>No traces match these filters</Empty.Title>
            <Empty.Description>Try a different name, trace ID, environment or release — or clear the filters to see every trace in this window.</Empty.Description>
            <Button size="sm" variant="outline" on:click={clearFilters}>
              <X class="size-3.5" /> Clear filters
            </Button>
          {:else}
            <Empty.Title>No traces yet</Empty.Title>
            <Empty.Description>Enable SDK tracing (<span class="font-mono">traces_sample_rate</span>) to see them here.</Empty.Description>
          {/if}
        </Empty.Header>
      </Empty.Root>
    {:else}
      {#if view === "1d" && timeline}
        <div class="mb-3">
          <!-- 1D strip as SVG: rect x/width/fill are presentation
               attributes, not inline styles, so they pass the
               Content-Security-Policy that forbids style attributes. -->
          <div class="max-h-96 overflow-y-auto">
            <svg class="w-full" height={timeline.height} role="img" aria-label="Traces on a single time axis. Each bar is one trace, positioned by start time and sized by duration.">
              {#each timeline.rows as r}
                <a href={traceHref(r.trace.traceId)} on:click={(ev) => openTrace(ev, r.trace.traceId)}>
                  <rect x={`${r.x}%`} y={r.lane * laneHeight + 4} width={`${r.w}%`} height="14" rx="3" fill={barFill(r.trace.status)}>
                    <title>{r.trace.name || "(unlabeled transaction)"} — {fmtDuration(r.trace.durationMs)}{r.trace.status ? ` — ${r.trace.status}` : ""}</title>
                  </rect>
                </a>
              {/each}
              <line x1="0%" y1={timeline.plotHeight} x2="100%" y2={timeline.plotHeight} stroke="var(--border)" />
              {#each timeline.ticks as tick, i}
                <text
                  x={`${(i / (timeline.ticks.length - 1)) * 100}%`}
                  y={timeline.plotHeight + 16}
                  font-size="10"
                  text-anchor={i === 0 ? "start" : i === timeline.ticks.length - 1 ? "end" : "middle"}
                  fill="var(--muted-foreground)">{tickLabel(tick, timeline.span)}</text>
              {/each}
            </svg>
          </div>
          <p class="mt-1 flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
            <span>One bar per trace on a single time axis (oldest → newest); length = duration, minimum visible width applied. Click a bar to open its waterfall.</span>
            <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-chart-2"></span> OK</span>
            <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-destructive"></span> Failed</span>
            <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-chart-3"></span> No status</span>
          </p>
        </div>
      {/if}
      <div class="divide-y divide-border rounded-md border border-border text-sm">
        {#each data.items as t}
          <a href={traceHref(t.traceId)} class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left hover:bg-muted" on:click={(ev) => openTrace(ev, t.traceId)}>
            <span class="min-w-0 flex-1 truncate font-medium">{t.name || "(unlabeled transaction)"}</span>
            {#if t.environment}<span class="font-mono text-xs text-muted-foreground">{t.environment}</span>{/if}
            {#if t.release}<span class="font-mono text-xs text-muted-foreground">{t.release}</span>{/if}
            <span class="font-mono text-xs text-muted-foreground tabular-nums">{t.spanCount} spans · {fmtDuration(t.durationMs)}</span>
            {#if t.status}<span class="font-mono text-xs text-muted-foreground">{t.status}</span>{/if}
            <span class="font-mono text-xs text-muted-foreground"><DateTime iso={t.end} /></span>
          </a>
        {/each}
      </div>
      {#if view === "1d"}
        <p class="mt-2 text-xs text-muted-foreground">
          Showing the latest {data.items.length} trace{data.items.length === 1 ? "" : "s"} in this window — refine the filters to narrow it down.
        </p>
      {:else}
        <TablePagination
          currentPage={page}
          {totalPages}
          totalCount={data.total_count}
          totalCapped={data.total_capped}
          perPage={perPage}
          noun="trace"
          pluralNoun="traces"
          onPageChange={(p) => void load(p)}
        />
      {/if}
    {/if}
  </Card.Content>
</Card.Root>
