<script lang="ts">
  import { onMount } from "svelte";
  import {
    api,
    type MetricAggregates,
    type MetricMonitorInput,
    type MetricSample,
    type MetricSampleDetail,
    type MetricTimeseries,
    type MetricType,
  } from "$lib/api";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import Badge from "$lib/components/badge.svelte";
  import DateTime from "$lib/components/DateTime.svelte";
  import TablePagination from "$lib/components/TablePagination.svelte";
  import SavedViews from "$lib/components/SavedViews.svelte";
  import { TriangleAlert, ArrowLeft, BellPlus, ChevronDown, ChevronRight, X } from "lucide-svelte";
  import { loadPersisted, savePersisted, isString, isStringIn } from "$lib/persisted";
  import { aggregateLabel, defaultAggregates, formatMetricValue, metricAggregates } from "$lib/metrics";
  import { isPlainPrimaryClick } from "$lib/links";
  import { toast } from "svelte-sonner";

  export let projectId: string;
  export let navigate: (path: string) => void;
  export let identity: { name: string; type: MetricType; unit: string };
  export let period: string;
  export let canManageMonitors: boolean;
  export let onBack: () => void;
  export let onSelectMetric: (id: { name: string; type: MetricType; unit: string }) => void;
  export let onCreateMonitor: (prefill: MetricMonitorInput) => void;

  const perPage = 25;

  // Filters persist across reloads. Aggregates start from the type's
  // chart defaults and are revalidated whenever the metric changes.
  let groupBy = loadPersisted<string>("splat.projectMetrics.groupBy", "", isString);
  let envFilter = loadPersisted<string>("splat.projectMetrics.environment", "", isString);
  let attrFilter = loadPersisted<string>("splat.projectMetrics.attributes", "", isString);
  let attrDraft = attrFilter;
  let selectedAggs: string[] = defaultAggregates(identity.type);
  $: savePersisted("splat.projectMetrics.groupBy", groupBy);
  $: savePersisted("splat.projectMetrics.environment", envFilter);
  $: savePersisted("splat.projectMetrics.attributes", attrFilter);

  let ts: MetricTimeseries | null = null;
  let aggregates: MetricAggregates | null = null;
  let headline: MetricAggregates | null = null;
  let attrKeys: { key: string; count: number }[] = [];
  let envs: string[] = [];
  let samples: MetricSample[] = [];
  let samplesTotal = 0;
  let samplesCapped = false;
  let page = 1;
  let sort = "-timestamp";
  let error = "";
  let loadedKey = "";
  let expandedId: number | null = null;
  let drilldowns: Record<number, MetricSampleDetail | null> = {};
  let drillErrors: Record<number, string> = {};

  const validAggs = (type: MetricType, list: string[]): string[] => {
    const allowed = metricAggregates[type] ?? [];
    const seen = new Set<string>();
    return list.filter((a) => {
      if (!allowed.includes(a) || seen.has(a)) return false;
      seen.add(a);
      return true;
    });
  };

  function params(extra?: { groupBy?: string; aggregate?: string[] }) {
    return {
      name: identity.name,
      type: identity.type,
      unit: identity.unit,
      period,
      environment: envFilter || undefined,
      attributes: attrFilter.trim() || undefined,
      groupBy: extra?.groupBy ?? groupBy,
      aggregate: extra?.aggregate ?? selectedAggs,
    };
  }

  async function loadChart() {
    error = "";
    try {
      const [t, a, h] = await Promise.all([
        api.projectMetricTimeseries(projectId, params()),
        api.projectMetricAggregates(projectId, params()),
        api.projectMetricAggregates(projectId, params({ groupBy: "", aggregate: headlineAggs() })),
      ]);
      ts = t;
      aggregates = a;
      headline = h;
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load metric.";
    }
  }

  function headlineAggs(): string[] {
    if (identity.type === "counter") return ["sum", "per_minute"];
    if (identity.type === "gauge") return ["avg", "min", "max", "last"];
    return ["p50", "p95", "p99", "avg"];
  }

  async function loadAttrs() {
    try {
      const res = await api.projectMetricAttributes(projectId, params());
      attrKeys = res.attributes;
      envs = res.environments;
    } catch {
      // Attribute suggestions are decorative; the chart still loads.
    }
  }

  async function loadSamples(nextPage: number) {
    error = "";
    try {
      const res = await api.projectMetricSamples(projectId, {
        ...params(),
        groupBy: undefined,
        aggregate: undefined,
        sort,
        limit: perPage,
        offset: (nextPage - 1) * perPage,
      });
      samples = res.items;
      samplesTotal = res.total_count;
      samplesCapped = res.total_capped;
      page = nextPage;
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load samples.";
    }
  }

  // Reset per-metric state when the metric itself changes.
  let lastIdentityKey = "";
  $: identityKey = `${identity.type}|${identity.name}|${identity.unit}`;
  $: if (identityKey !== lastIdentityKey) {
    lastIdentityKey = identityKey;
    selectedAggs = defaultAggregates(identity.type);
    page = 1;
    sort = "-timestamp";
    expandedId = null;
    drilldowns = {};
    ts = null;
    aggregates = null;
    headline = null;
    loadedKey = "";
    void loadAttrs();
  }

  $: chartKey = [identityKey, period, envFilter, attrFilter, groupBy, selectedAggs.join(",")].join("|");
  $: if (chartKey !== loadedKey) {
    loadedKey = chartKey;
    void loadChart();
    void loadSamples(1);
  }

  $: totalPages = samplesCapped
    ? page + (samples.length === perPage ? 1 : 0)
    : Math.max(1, Math.ceil(samplesTotal / perPage));

  function toggleAgg(agg: string) {
    if (selectedAggs.includes(agg)) {
      if (selectedAggs.length > 1) selectedAggs = selectedAggs.filter((a) => a !== agg);
    } else if (selectedAggs.length < 5) {
      selectedAggs = [...selectedAggs, agg];
    } else {
      toast.error("At most 5 aggregates share a chart — remove one first.");
    }
  }

  function clearFilters() {
    envFilter = "";
    groupBy = "";
    attrFilter = "";
    attrDraft = "";
    selectedAggs = defaultAggregates(identity.type);
  }

  function hasFilters(): boolean {
    return !!(envFilter || groupBy || attrFilter.trim());
  }

  function applyAttrDraft() {
    attrFilter = attrDraft;
  }

  async function expandSample(smp: MetricSample) {
    if (expandedId === smp.id) {
      expandedId = null;
      return;
    }
    expandedId = smp.id;
    if (drilldowns[smp.id] !== undefined) return;
    drilldowns = { ...drilldowns, [smp.id]: null };
    try {
      drilldowns = { ...drilldowns, [smp.id]: await api.projectMetricSample(projectId, smp.id) };
    } catch (e) {
      drilldowns = { ...drilldowns, [smp.id]: null };
      drillErrors = { ...drillErrors, [smp.id]: e instanceof Error ? e.message : "Failed to load sample." };
    }
  }

  function attrText(v: unknown): string {
    return typeof v === "string" ? v : JSON.stringify(v);
  }

  function openTrace(traceId: string) {
    if (traceId) navigate(`/projects/${projectId}/traces/${encodeURIComponent(traceId)}`);
  }

  function sortBy(field: "timestamp" | "value") {
    // Clicking a header toggles its direction; newest/largest first is
    // the descending ("-" prefixed) default.
    if (field === "timestamp") {
      sort = sort === "-timestamp" ? "timestamp" : "-timestamp";
    } else {
      sort = sort === "-value" ? "value" : "-value";
    }
    void loadSamples(1);
  }

  function sortArrow(field: "timestamp" | "value"): string {
    if (field === "timestamp") return sort === "-timestamp" ? "↓" : sort === "timestamp" ? "↑" : "";
    return sort === "-value" ? "↓" : sort === "value" ? "↑" : "";
  }

  function createMonitor() {
    onCreateMonitor({
      name: "",
      metricName: identity.name,
      metricType: identity.type,
      unit: identity.unit,
      anyUnit: false,
      aggregate: selectedAggs[0] ?? defaultAggregates(identity.type)[0],
      query: attrFilter.trim(),
      environment: envFilter,
      groupBy,
      windowMinutes: 15,
      comparison: "above",
      threshold: 0,
    });
  }

  function applyView(filters: Record<string, string>) {
    const name = filters.metricName ?? "";
    const type = filters.metricType ?? "";
    const unit = filters.metricUnit ?? "";
    if (name && (type === "counter" || type === "gauge" || type === "distribution")) {
      onSelectMetric({ name, type, unit });
    }
    groupBy = filters.groupBy ?? "";
    envFilter = filters.environment ?? "";
    attrFilter = filters.attributes ?? "";
    attrDraft = attrFilter;
    if (filters.aggregate) selectedAggs = validAggs(identity.type, filters.aggregate.split(","));
  }

  // --- chart geometry ---
  const W = 720;
  const H = 220;
  const ML = 64;
  const MR = 16;
  const MT = 12;
  const MB = 30;
  $: domain = (() => {
    let min = Infinity;
    let max = -Infinity;
    for (const s of ts?.series ?? []) {
      for (const p of s.points) {
        if (p.value !== null) {
          if (p.value < min) min = p.value;
          if (p.value > max) max = p.value;
        }
      }
    }
    if (!Number.isFinite(min)) return { min: 0, max: 1 };
    if (min === max) {
      const pad = Math.max(Math.abs(min) * 0.1, 1);
      return { min: min - pad, max: max + pad };
    }
    const pad = (max - min) * 0.08;
    return { min: min - pad, max: max + pad };
  })();

  function xAt(i: number, n: number): number {
    if (n <= 1) return ML + (W - ML - MR) / 2;
    return ML + (i / (n - 1)) * (W - ML - MR);
  }
  function yAt(v: number): number {
    const t = (v - domain.min) / (domain.max - domain.min);
    return MT + (1 - t) * (H - MT - MB);
  }
  function seriesPath(points: { value: number | null }[]): string {
    let d = "";
    let pen = false;
    points.forEach((p, i) => {
      if (p.value === null) {
        pen = false;
        return;
      }
      const x = xAt(i, points.length).toFixed(1);
      const y = yAt(p.value).toFixed(1);
      d += pen ? ` L${x},${y}` : ` M${x},${y}`;
      pen = true;
    });
    return d.trim();
  }
  function bucketLabel(iso: string): string {
    const d = new Date(iso);
    return d.toLocaleString(undefined, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" });
  }
  function seriesColor(i: number): string {
    return `var(--chart-${(i % 5) + 1})`;
  }
  function groupLabel(g: string | null): string {
    return g === null ? "(no value)" : g;
  }
  function headlineFigures(): { label: string; value: number | null }[] {
    const row = headline?.rows?.[0];
    if (!row) return [];
    return headlineAggs().map((a) => ({ label: aggregateLabel(a), value: row.values[a] ?? null }));
  }

  onMount(() => {
    void loadAttrs();
  });
</script>

<div class="space-y-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <button class="flex items-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-muted" on:click={onBack}>
      <ArrowLeft class="size-3" /> Back to metrics
    </button>
    {#if canManageMonitors}
      <Button size="sm" variant="outline" on:click={createMonitor}><BellPlus class="mr-1 size-4" /> Create monitor</Button>
    {/if}
  </div>

  <div class="flex flex-wrap items-baseline gap-x-3 gap-y-1">
    <h2 class="font-mono text-xl font-semibold tracking-tight">{identity.name}</h2>
    <Badge>{identity.type}</Badge>
    {#if identity.unit}<Badge variant="secondary">{identity.unit}</Badge>{/if}
  </div>

  <SavedViews
    scope="metrics"
    projectId={Number(projectId)}
    filters={{
      metricName: identity.name,
      metricType: identity.type,
      metricUnit: identity.unit,
      period,
      aggregate: selectedAggs.join(","),
      groupBy,
      attributes: attrFilter.trim(),
      environment: envFilter,
    }}
    apply={applyView}
  />

  <form
    class="flex flex-wrap items-end gap-2"
    on:submit={(e) => {
      e.preventDefault();
      applyAttrDraft();
    }}
  >
    <label class="flex flex-col gap-1 text-xs">
      <span class="text-muted-foreground">Environment</span>
      <select
        class="h-9 rounded-md border border-input bg-background px-2 text-sm"
        bind:value={envFilter}
        aria-label="Filter by environment"
      >
        <option value="">All environments</option>
        {#each envs as env}<option value={env}>{env}</option>{/each}
      </select>
    </label>
    <label class="flex flex-col gap-1 text-xs">
      <span class="text-muted-foreground">Group by attribute</span>
      <select
        class="h-9 rounded-md border border-input bg-background px-2 text-sm"
        bind:value={groupBy}
        aria-label="Group chart by attribute"
      >
        <option value="">No grouping</option>
        {#each attrKeys.filter((a) => !a.key.startsWith("sentry.")) as a}<option value={a.key}>{a.key}</option>{/each}
      </select>
    </label>
    <label class="flex min-w-52 flex-1 flex-col gap-1 text-xs">
      <span class="text-muted-foreground">Attribute filter</span>
      <Input
        bind:value={attrDraft}
        aria-label="Filter samples by attributes"
        placeholder="carrier:dhl status>=400"
        on:change={applyAttrDraft}
      />
      <span class="text-muted-foreground">Same syntax as Logs; applies to the chart and samples.</span>
    </label>
    {#if hasFilters() || [...selectedAggs].sort().join() !== [...defaultAggregates(identity.type)].sort().join()}
      <Button type="button" size="sm" variant="outline" on:click={clearFilters}><X class="mr-1 size-3" /> Clear filters</Button>
    {/if}
  </form>

  <div class="flex flex-wrap items-center gap-1" role="group" aria-label="Aggregates">
    <span class="mr-1 text-xs text-muted-foreground">Aggregates:</span>
    {#each metricAggregates[identity.type] as agg}
      <button
        class="rounded-full border px-2.5 py-1 text-xs font-medium transition-colors {selectedAggs.includes(agg)
          ? 'border-primary bg-primary text-primary-foreground'
          : 'border-input text-muted-foreground hover:bg-muted hover:text-foreground'}"
        aria-pressed={selectedAggs.includes(agg)}
        on:click={() => toggleAgg(agg)}
      >
        {aggregateLabel(agg)}
      </button>
    {/each}
  </div>

  {#if error}
    <Alert.Root variant="destructive">
      <TriangleAlert />
      <Alert.Title>Couldn't load the metric</Alert.Title>
      <Alert.Description>{error} Check the filter syntax (e.g. carrier:dhl) and try again.</Alert.Description>
    </Alert.Root>
  {/if}

  {#if headline}
    <div class="flex flex-wrap gap-x-8 gap-y-2">
      {#each headlineFigures() as f}
        <div>
          <p class="text-2xl font-semibold tracking-tight tabular-nums">{formatMetricValue(f.value)}</p>
          <p class="text-muted-foreground text-xs">{f.label} · whole window</p>
        </div>
      {/each}
    </div>
    {#if headline.sampled}<p class="text-xs text-muted-foreground">Percentiles and grouped reads are computed from the most recent 200,000 samples.</p>{/if}
  {/if}

  <Card.Root class="gap-0">
    <Card.Header>
      <Card.Title class="text-sm">{identity.name} over time</Card.Title>
      <Card.Description>
        {#if ts}
          {ts.buckets.length} buckets of {ts.intervalSeconds < 3600 ? `${ts.intervalSeconds / 60}m` : ts.intervalSeconds === 3600 ? "1h" : `${ts.intervalSeconds / 3600}h`} · gaps are buckets with no samples.
        {:else}
          Loading…
        {/if}
      </Card.Description>
    </Card.Header>
    <Card.Content>
      {#if !ts}
        <Skeleton class="h-56 w-full" />
      {:else if ts.series.length === 0}
        <p class="py-8 text-center text-sm text-muted-foreground">No samples in this window. Widen the period or clear the filters.</p>
      {:else}
        <svg viewBox={`0 0 ${W} ${H}`} class="w-full" role="img" aria-label={`Chart of ${identity.name}`}>
          {#each [domain.min, (domain.min + domain.max) / 2, domain.max] as tick}
            <line x1={ML} x2={W - MR} y1={yAt(tick)} y2={yAt(tick)} stroke="var(--border)" stroke-width="1" />
            <text x={ML - 8} y={yAt(tick) + 4} font-size="10" text-anchor="end" fill="var(--muted-foreground)">{formatMetricValue(tick)}</text>
          {/each}
          {#each ts.buckets as b, i}
            {#if i === 0 || i === ts.buckets.length - 1 || i === Math.floor((ts.buckets.length - 1) / 2)}
              <text
                x={xAt(i, ts.buckets.length)}
                y={H - 8}
                font-size="10"
                text-anchor={i === 0 ? "start" : i === ts.buckets.length - 1 ? "end" : "middle"}
                fill="var(--muted-foreground)">{bucketLabel(b)}</text
              >
            {/if}
          {/each}
          {#each ts.series as s, si}
            <path d={seriesPath(s.points)} fill="none" stroke={seriesColor(si)} stroke-width="2" vector-effect="non-scaling-stroke" stroke-linejoin="round" />
            {#each s.points as p, i}
              {#if p.value !== null && s.points.filter((q) => q.value !== null).length <= 2}
                <circle cx={xAt(i, s.points.length)} cy={yAt(p.value)} r="3" fill={seriesColor(si)} />
              {/if}
            {/each}
          {/each}
        </svg>
        <div class="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-xs">
          {#each ts.series as s, si}
            <span class="flex items-center gap-1.5">
              <span class="size-2 rounded-full" style={`background: ${seriesColor(si)}`}></span>
              {aggregateLabel(s.aggregate)}{#if groupBy} · {groupLabel(s.group)}{/if}
            </span>
          {/each}
        </div>
        {#if ts.groupTruncated}
          <p class="mt-1 text-xs text-muted-foreground">More than 5 groups exist — the chart shows the five with the most samples.</p>
        {/if}
        {#if ts.sampled}
          <p class="mt-1 text-xs text-muted-foreground">Computed from the most recent 200,000 samples; older buckets may be incomplete.</p>
        {/if}
      {/if}
    </Card.Content>
  </Card.Root>

  {#if aggregates && groupBy}
    <Card.Root class="gap-0">
      <Card.Header>
        <Card.Title class="text-sm">By {groupBy}</Card.Title>
        <Card.Description>Each value's aggregate over the whole window.</Card.Description>
      </Card.Header>
      <Card.Content>
        <div class="divide-y divide-border text-sm">
          {#each aggregates.rows as row}
            <div class="flex flex-wrap items-center gap-x-3 gap-y-1 py-1.5 text-xs">
              <span class="min-w-32 flex-1 truncate font-medium">{groupLabel(row.group)}</span>
              {#each selectedAggs as agg}
                <span class="tabular-nums text-muted-foreground">{aggregateLabel(agg).toLowerCase()} {formatMetricValue(row.values[agg])}</span>
              {/each}
            </div>
          {/each}
        </div>
      </Card.Content>
    </Card.Root>
  {/if}

  <Card.Root class="gap-0">
    <Card.Header>
      <Card.Title class="text-sm">Samples</Card.Title>
      <Card.Description>Click a sample to see what else its trace holds.</Card.Description>
    </Card.Header>
    <Card.Content>
      {#if samples.length === 0 && !error}
        <p class="py-6 text-center text-sm text-muted-foreground">
          No samples match. {#if hasFilters()}<button class="underline" on:click={clearFilters}>Clear the filters</button> or widen the period.{:else}Widen the period above.{/if}
        </p>
      {:else}
        <div class="divide-y divide-border rounded-md border border-border text-sm">
          {#each samples as smp}
            <div>
              <button
                class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left hover:bg-muted"
                aria-expanded={expandedId === smp.id}
                on:click={() => void expandSample(smp)}
              >
                {#if expandedId === smp.id}<ChevronDown class="size-4 shrink-0" />{:else}<ChevronRight class="size-4 shrink-0" />{/if}
                <span class="font-mono font-semibold tabular-nums">{formatMetricValue(smp.value)}{#if identity.unit}&nbsp;{identity.unit}{/if}</span>
                <span class="text-xs text-muted-foreground"><DateTime iso={smp.timestamp} /></span>
                {#if smp.environment}<span class="text-xs text-muted-foreground">{smp.environment}</span>{/if}
                <span class="flex flex-wrap gap-1">
                  {#each Object.entries(smp.attributes).filter(([k]) => !k.startsWith("sentry.")).slice(0, 3) as [k, v]}
                    <span class="rounded bg-muted px-1.5 py-0.5 text-[11px]">{k}: <span class="break-all">{attrText(v)}</span></span>
                  {/each}
                </span>
                {#if smp.traceId}
                  <span
                    class="ml-auto shrink-0 font-mono text-xs text-link hover:underline"
                    role="link"
                    tabindex="0"
                    title="Open trace"
                    on:click|stopPropagation={() => openTrace(smp.traceId)}
                    on:keydown={(e) => {
                      if (e.key === "Enter") openTrace(smp.traceId);
                    }}>trace:{smp.traceId.slice(0, 8)}</span
                  >
                {/if}
              </button>
              {#if expandedId === smp.id}
                <div class="border-t border-border bg-muted/40 p-3 text-xs" role="region" aria-label="Sample details">
                  {#if drillErrors[smp.id]}
                    <p class="text-destructive">{drillErrors[smp.id]}</p>
                  {:else if !drilldowns[smp.id]}
                    <Skeleton class="h-20 w-full" />
                  {:else}
                    {@const d = drilldowns[smp.id]}
                    {#if d}
                      <div class="grid gap-3 md:grid-cols-2">
                        <div class="space-y-1">
                          <p class="font-semibold">Sample</p>
                          <p>Value <span class="font-mono tabular-nums">{formatMetricValue(d.sample.value)}</span>{#if identity.unit}&nbsp;{identity.unit}{/if}</p>
                          <p>Time <DateTime iso={d.sample.timestamp} /></p>
                          {#if d.sample.environment}<p>Environment {d.sample.environment}</p>{/if}
                          {#if d.sample.release}<p>Release <span class="font-mono">{d.sample.release}</span></p>{/if}
                          {#if d.sample.spanId}<p>Span <span class="font-mono">{d.sample.spanId}</span></p>{/if}
                          {#if Object.keys(d.sample.attributes).length}
                            <div class="flex flex-wrap gap-1 pt-1">
                              {#each Object.entries(d.sample.attributes) as [k, v]}
                                <span class="rounded bg-background px-1.5 py-0.5">{k}: <span class="break-all">{attrText(v)}</span></span>
                              {/each}
                            </div>
                          {/if}
                        </div>
                        <div class="space-y-1">
                          <p class="font-semibold">Same trace</p>
                          {#if d.sample.traceId}
                            <p>
                              <a
                                href={`/projects/${projectId}/traces/${encodeURIComponent(d.sample.traceId)}`}
                                class="text-link hover:underline"
                                on:click={(e) => {
                                  if (isPlainPrimaryClick(e)) {
                                    e.preventDefault();
                                    openTrace(d.sample.traceId);
                                  }
                                }}>Open the trace ({d.trace.spanCount ?? d.trace.spans.length} spans)</a
                              >
                            </p>
                            <p>
                              Errors ({d.trace.errorCount ?? d.trace.errors.length}): {#if d.trace.errors.length}
                                {#each d.trace.errors.slice(0, 3) as err}
                                  <a href={`/issues/${err.issueId}`} class="text-link hover:underline" on:click|preventDefault={() => navigate(`/issues/${err.issueId}`)}>{err.title}</a>
                                {/each}
                              {:else}none stored{/if}
                            </p>
                            <p>Logs ({d.trace.logCount ?? d.trace.logs.length}) — open the trace to read them.</p>
                            {#if d.trace.metrics.length > 1}
                              <p>
                                Other metrics here:
                                {#each d.trace.metrics.filter((o) => o.id !== d.sample.id).slice(0, 4) as o}
                                  <span class="mr-2 font-mono">{o.name}={formatMetricValue(o.value)}</span>
                                {/each}
                              </p>
                            {/if}
                          {:else}
                            <p class="text-muted-foreground">This sample carries no trace id, so there is no trace context to show.</p>
                          {/if}
                        </div>
                      </div>
                    {/if}
                  {/if}
                </div>
              {/if}
            </div>
          {/each}
        </div>
        <div class="flex flex-wrap items-center justify-between gap-2 pt-2">
          <div class="flex gap-1 text-xs" role="group" aria-label="Sort samples">
            <button class="rounded-md border px-2 py-1 hover:bg-muted" aria-pressed={sort.startsWith("-")} on:click={() => sortBy("timestamp")}>Time {sortArrow("timestamp")}</button>
            <button class="rounded-md border px-2 py-1 hover:bg-muted" aria-pressed={sort.includes("value")} on:click={() => sortBy("value")}>Value {sortArrow("value")}</button>
          </div>
          <TablePagination
            currentPage={page}
            {totalPages}
            totalCount={samplesTotal}
            totalCapped={samplesCapped}
            perPage={perPage}
            noun="sample"
            pluralNoun="samples"
            onPageChange={(p) => void loadSamples(p)}
          />
        </div>
      {/if}
    </Card.Content>
  </Card.Root>
</div>
