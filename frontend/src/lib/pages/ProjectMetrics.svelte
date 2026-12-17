<script lang="ts">
  import { onMount } from "svelte";
  import {
    api,
    type MetricMonitorInput,
    type MetricSummary,
    type MetricType,
    type MetricsOverview,
  } from "$lib/api";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import * as Empty from "$lib/components/ui/empty/index.js";
  import * as Tabs from "$lib/components/ui/tabs/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Badge from "$lib/components/badge.svelte";
  import Button from "$lib/components/button.svelte";
  import Input from "$lib/components/input.svelte";
  import DateTime from "$lib/components/DateTime.svelte";
  import TrendSparkline from "$lib/components/TrendSparkline.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import MetricDetail from "$lib/pages/MetricDetail.svelte";
  import MetricMonitorForm from "$lib/pages/MetricMonitorForm.svelte";
  import { TriangleAlert, ChartLine, BellPlus, Pencil, Trash2 } from "lucide-svelte";
  import { loadPersisted, savePersisted, isString } from "$lib/persisted";
  import { queryParam, replaceQuery } from "$lib/urlquery";
  import { normalizePerformancePeriod } from "$lib/period";
  import { formatMetricValue, monitorRuleText } from "$lib/metrics";
  import { deltaTone, formatDelta, toneClass } from "$lib/performance";
  import { toast } from "svelte-sonner";

  export let projectId: string;
  export let navigate: (path: string) => void;
  export let isAdmin: boolean = false;

  const periods = [
    { value: "1d", label: "1D" },
    { value: "7d", label: "7D" },
    { value: "30d", label: "30D" },
    { value: "90d", label: "Last 90 days" },
  ];

  let period = normalizePerformancePeriod(
    queryParam(window.location.search, "period") ??
      loadPersisted<string>("splat.projectMetrics.period", "7d"),
  );
  $: savePersisted("splat.projectMetrics.period", period);
  $: replaceQuery({ period: period === "7d" ? null : period });

  interface Identity {
    name: string;
    type: MetricType;
    unit: string;
  }
  function identityFromURL(): Identity | null {
    const name = queryParam(window.location.search, "metricName");
    const type = queryParam(window.location.search, "metricType");
    if (!name || (type !== "counter" && type !== "gauge" && type !== "distribution")) return null;
    return { name, type, unit: queryParam(window.location.search, "metricUnit") ?? "" };
  }
  let selected: Identity | null = identityFromURL();
  $: replaceQuery({
    metricName: selected?.name ?? null,
    metricType: selected?.type ?? null,
    metricUnit: selected?.unit || null,
  });

  let overview: MetricsOverview | null = null;
  let metrics: MetricSummary[] = [];
  let error = "";
  let search = loadPersisted<string>("splat.projectMetrics.search", "", isString);
  $: savePersisted("splat.projectMetrics.search", search);

  let monitors: Awaited<ReturnType<typeof api.projectMetricMonitors>> = [];
  let monitorsLoaded = false;
  let monitorForm: { input: MetricMonitorInput; id: number | null } | null = null;
  let confirmDeleteMonitor: number | null = null;
  let deleteBusy = false;

  async function load() {
    error = "";
    try {
      const [ov, list] = await Promise.all([
        api.projectMetricsOverview(projectId, { period }),
        api.projectMetrics(projectId, { period }),
      ]);
      overview = ov;
      metrics = list.items;
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load metrics.";
    }
  }

  async function loadMonitors() {
    try {
      monitors = await api.projectMetricMonitors(projectId);
      monitorsLoaded = true;
    } catch {
      monitorsLoaded = false;
    }
  }

  let loadedKey = "";
  $: key = `${projectId}|${period}`;
  $: if (key !== loadedKey) {
    loadedKey = key;
    void load();
  }

  onMount(() => {
    void loadMonitors();
  });

  $: filtered = search.trim()
    ? metrics.filter((m) => m.name.toLowerCase().includes(search.trim().toLowerCase()))
    : metrics;
  $: totalSamples = metrics.reduce((s, m) => s + m.count, 0);
  $: mostActive = [...metrics].sort((a, b) => b.count - a.count).slice(0, 5);
  $: volumeMax = Math.max(1, ...(overview?.series ?? []).map((p) => p.counter + p.gauge + p.distribution));

  function selectMetric(m: MetricSummary) {
    selected = { name: m.name, type: m.type, unit: m.unit };
  }

  function openNewMonitor(prefill?: MetricMonitorInput) {
    const first = metrics[0];
    monitorForm = {
      id: null,
      input:
        prefill ??
        (first
          ? {
              name: "",
              metricName: first.name,
              metricType: first.type,
              unit: first.unit,
              anyUnit: false,
              aggregate: first.type === "distribution" ? "p95" : first.type === "gauge" ? "avg" : "sum",
              query: "",
              environment: "",
              groupBy: "",
              windowMinutes: 15,
              comparison: "above",
              threshold: 0,
            }
          : {
              name: "",
              metricName: "",
              metricType: "distribution",
              unit: "",
              anyUnit: true,
              aggregate: "p95",
              query: "",
              environment: "",
              groupBy: "",
              windowMinutes: 15,
              comparison: "above",
              threshold: 0,
            }),
    };
  }

  function openEditMonitor(id: number) {
    const m = monitors.find((x) => x.id === id);
    if (!m) return;
    monitorForm = {
      id: m.id,
      input: {
        name: m.name,
        metricName: m.metricName,
        metricType: m.metricType,
        unit: m.unit,
        anyUnit: m.anyUnit,
        aggregate: m.aggregate,
        query: m.query,
        environment: m.environment,
        groupBy: m.groupBy,
        windowMinutes: m.windowMinutes,
        comparison: m.comparison,
        threshold: m.threshold,
      },
    };
  }

  async function saveMonitor(input: MetricMonitorInput) {
    if (!monitorForm) return;
    if (monitorForm.id) {
      await api.updateMetricMonitor(projectId, monitorForm.id, input);
      toast.success("Metric monitor updated.");
    } else {
      await api.createMetricMonitor(projectId, input);
      toast.success("Metric monitor created — it opens an issue when the rule breaches.");
    }
    await loadMonitors();
  }

  async function deleteMonitor() {
    if (confirmDeleteMonitor === null) return;
    deleteBusy = true;
    try {
      await api.deleteMetricMonitor(projectId, confirmDeleteMonitor);
      await loadMonitors();
      toast.success("Metric monitor deleted; its open issue was resolved.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not delete the monitor.");
    } finally {
      deleteBusy = false;
      confirmDeleteMonitor = null;
    }
  }
</script>

{#if selected}
  <MetricDetail
    {projectId}
    {navigate}
    identity={selected}
    {period}
    canManageMonitors={isAdmin}
    onBack={() => (selected = null)}
    onSelectMetric={(id) => (selected = id)}
    onCreateMonitor={(prefill) => openNewMonitor(prefill)}
  />
{:else}
  <div class="space-y-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <p class="text-sm font-semibold">Metrics</p>
      <Tabs.Root bind:value={period}>
        <Tabs.List aria-label="Period">
          {#each periods as p}
            <Tabs.Trigger value={p.value}>{p.label}</Tabs.Trigger>
          {/each}
        </Tabs.List>
      </Tabs.Root>
    </div>

    {#if error}
      <Alert.Root variant="destructive">
        <TriangleAlert />
        <Alert.Title>Couldn't load metrics</Alert.Title>
        <Alert.Description>{error}</Alert.Description>
      </Alert.Root>
    {:else if !overview}
      <div class="grid gap-4 lg:grid-cols-2" role="status" aria-label="Loading metrics">
        <Card.Root><Card.Content class="pt-6"><Skeleton class="h-28 w-full" /></Card.Content></Card.Root>
        <Card.Root><Card.Content class="pt-6"><Skeleton class="h-28 w-full" /></Card.Content></Card.Root>
        <Card.Root class="lg:col-span-2"><Card.Content class="pt-6"><Skeleton class="h-48 w-full" /></Card.Content></Card.Root>
      </div>
    {:else if metrics.length === 0}
      <Card.Root class="gap-0">
        <Card.Header>
          <Card.Title>Application metrics</Card.Title>
          <Card.Description>Counters, gauges and distributions your SDKs send as <span class="font-mono">trace_metric</span> items.</Card.Description>
        </Card.Header>
        <Card.Content>
          <Empty.Root class="border-0">
            <Empty.Header>
              <span class="bg-muted flex size-12 items-center justify-center rounded-xl">
                <ChartLine class="text-muted-foreground size-6" />
              </span>
              <Empty.Title>No metrics in this window</Empty.Title>
              <Empty.Description>
                Record one from your app and it shows up here within seconds: <span class="font-mono">Sentry.metrics.count("orders.created", 1)</span>,
                <span class="font-mono">Sentry.metrics.gauge("queue.depth", 42)</span> or
                <span class="font-mono">{`Sentry.metrics.distribution("checkout.duration", 245.7, { unit: "millisecond" })`}</span> (JS SDK 10.25+,
                Python 2.44+, Ruby 6.3+).
              </Empty.Description>
            </Empty.Header>
          </Empty.Root>
        </Card.Content>
      </Card.Root>
    {:else}
      <div class="grid gap-4 lg:grid-cols-2">
        <Card.Root class="gap-0">
          <Card.Header>
            <Card.Title class="text-sm">Overview</Card.Title>
            <Card.Description>Against the previous {period} window.</Card.Description>
          </Card.Header>
          <Card.Content>
            <div class="flex flex-wrap items-baseline gap-x-8 gap-y-2">
              <div>
                <p class="text-3xl font-semibold tracking-tight tabular-nums">{overview.current.metrics.toLocaleString()}</p>
                <p class="text-muted-foreground text-xs">
                  metrics <span class={toneClass(deltaTone(overview.current.metrics, overview.previous.metrics, false))}>{formatDelta(overview.current.metrics, overview.previous.metrics)}</span>
                </p>
              </div>
              <div>
                <p class="text-3xl font-semibold tracking-tight tabular-nums">{overview.current.samples.toLocaleString()}</p>
                <p class="text-muted-foreground text-xs">
                  samples <span class={toneClass(deltaTone(overview.current.samples, overview.previous.samples, false))}>{formatDelta(overview.current.samples, overview.previous.samples)}</span>
                </p>
              </div>
              <div>
                <p class="text-xl font-semibold tabular-nums">{overview.current.samplesPerMinute.toFixed(1)}/min</p>
                <p class="text-muted-foreground text-xs">sample rate</p>
              </div>
              <div>
                <p class="text-sm font-medium tabular-nums">
                  {#if overview.current.lastSeen}<DateTime iso={overview.current.lastSeen} relative />{:else}—{/if}
                </p>
                <p class="text-muted-foreground text-xs">last sample</p>
              </div>
            </div>
            {#if mostActive.length}
              <div class="mt-3 divide-y divide-border border-t border-border">
                {#each mostActive as m}
                  <button class="flex w-full items-center justify-between gap-3 py-1.5 text-left text-xs hover:bg-muted" on:click={() => selectMetric(m)}>
                    <span class="min-w-0 truncate font-mono font-medium">{m.name}</span>
                    <span class="shrink-0 tabular-nums text-muted-foreground">
                      {m.count.toLocaleString()} · {totalSamples ? Math.round((m.count / totalSamples) * 100) : 0}%
                    </span>
                  </button>
                {/each}
              </div>
            {/if}
          </Card.Content>
        </Card.Root>

        <Card.Root class="gap-0">
          <Card.Header>
            <Card.Title class="text-sm">Samples by type</Card.Title>
          </Card.Header>
          <Card.Content>
            <div class="flex h-28 items-end gap-0.5" role="img" aria-label="Samples per bucket by metric type">
              {#each overview.series as p}
                {@const total = p.counter + p.gauge + p.distribution}
                <div class="flex flex-1 flex-col-reverse overflow-hidden rounded-sm bg-muted" style="height: 100%" title={`${p.bucket}: ${total} samples`}>
                  <div class="bg-[var(--chart-1)]" style={`height: ${(p.counter / volumeMax) * 100}%`}></div>
                  <div class="bg-[var(--chart-2)]" style={`height: ${(p.gauge / volumeMax) * 100}%`}></div>
                  <div class="bg-[var(--chart-3)]" style={`height: ${(p.distribution / volumeMax) * 100}%`}></div>
                </div>
              {/each}
            </div>
            <div class="mt-2 flex flex-wrap gap-4 text-xs text-muted-foreground">
              <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-[var(--chart-1)]"></span> Counter</span>
              <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-[var(--chart-2)]"></span> Gauge</span>
              <span class="flex items-center gap-1"><span class="size-2 rounded-sm bg-[var(--chart-3)]"></span> Distribution</span>
            </div>
          </Card.Content>
        </Card.Root>
      </div>

      <Card.Root class="gap-0">
        <Card.Header class="flex-row items-start justify-between gap-2">
          <div>
            <Card.Title>All metrics</Card.Title>
            <Card.Description>Click a metric to chart it. Name + type + unit is one metric.</Card.Description>
          </div>
          <Input bind:value={search} aria-label="Search metrics by name" placeholder="Search metrics…" class="w-44" />
        </Card.Header>
        <Card.Content>
          {#if filtered.length === 0}
            <p class="py-6 text-center text-sm text-muted-foreground">
              No metric names match “{search}”. <button class="underline" on:click={() => (search = "")}>Clear the search</button>
            </p>
          {:else}
            <div class="divide-y divide-border rounded-md border border-border">
              {#each filtered as m}
                <button class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left text-sm hover:bg-muted" on:click={() => selectMetric(m)}>
                  <span class="min-w-0 flex-1 truncate font-mono text-xs font-medium" title={m.name}>{m.name}</span>
                  <Badge>{m.type}</Badge>
                  {#if m.unit}<span class="font-mono text-xs text-muted-foreground">{m.unit}</span>{/if}
                  <span class="w-24 shrink-0"><TrendSparkline trend={m.sparkline} label={`${m.name} activity`} /></span>
                  <span class="w-28 shrink-0 text-right font-mono text-xs tabular-nums">
                    {formatMetricValue(m.lastValue)}{#if m.unit}&nbsp;{m.unit}{/if}
                    <span class="block text-muted-foreground">{m.count.toLocaleString()} samples</span>
                  </span>
                  <span class="w-28 shrink-0 text-right text-xs text-muted-foreground"><DateTime iso={m.lastSeen} relative /></span>
                </button>
              {/each}
            </div>
          {/if}
        </Card.Content>
      </Card.Root>
    {/if}

    {#if monitorsLoaded}
      <Card.Root class="gap-0">
        <Card.Header class="flex-row items-start justify-between gap-2">
          <div>
            <Card.Title>Metric monitors</Card.Title>
            <Card.Description>
              A breach opens an ordinary issue that alerts like any other; coming back under the line resolves it.
              {#if !isAdmin}Creating monitors needs an instance admin.{/if}
            </Card.Description>
          </div>
          {#if isAdmin}
            <Button size="sm" variant="outline" on:click={() => openNewMonitor()}><BellPlus class="mr-1 size-4" /> New monitor</Button>
          {/if}
        </Card.Header>
        <Card.Content>
          {#if monitors.length === 0}
            <p class="py-4 text-center text-sm text-muted-foreground">
              No metric monitors yet. {#if isAdmin}Create one to open an issue when a metric crosses a threshold.{:else}An instance admin can create one.{/if}
            </p>
          {:else}
            <div class="divide-y divide-border rounded-md border border-border text-sm">
              {#each monitors as mon}
                <div class="flex flex-wrap items-center gap-x-3 gap-y-1 p-2">
                  <span class="min-w-0 flex-1">
                    <span class="font-medium">{mon.name}</span>
                    <span class="block text-xs text-muted-foreground">
                      {monitorRuleText(mon)}{#if mon.environment} in {mon.environment}{/if}{#if mon.groupBy} · by {mon.groupBy}{/if}{#if mon.query} · {mon.query}{/if}
                    </span>
                  </span>
                  <Badge variant={mon.status === "alerting" ? "destructive" : "secondary"}>{mon.status}</Badge>
                  <span class="text-xs tabular-nums text-muted-foreground">
                    {#if mon.lastValue !== null}
                      last {formatMetricValue(mon.lastValue)}{#if mon.lastEvaluatedAt} · <DateTime iso={mon.lastEvaluatedAt} relative />{/if}
                    {:else}
                      not read yet
                    {/if}
                  </span>
                  {#if mon.issueId}
                    <button class="text-xs text-link hover:underline" on:click={() => navigate(`/issues/${mon.issueId}`)}>issue</button>
                  {/if}
                  {#if isAdmin}
                    <span class="flex gap-1">
                      <Button size="sm" variant="outline" on:click={() => openEditMonitor(mon.id)}><Pencil class="size-3" /> Edit</Button>
                      <Button size="sm" variant="outline" on:click={() => (confirmDeleteMonitor = mon.id)}><Trash2 class="size-3" /> Delete</Button>
                    </span>
                  {/if}
                </div>
              {/each}
            </div>
          {/if}
        </Card.Content>
      </Card.Root>
    {/if}
  </div>
{/if}

{#if monitorForm}
  <MetricMonitorForm
    initial={monitorForm.input}
    {metrics}
    editingId={monitorForm.id}
    onClose={() => (monitorForm = null)}
    onSave={saveMonitor}
  />
{/if}

<ConfirmDialog
  open={confirmDeleteMonitor !== null}
  title="Delete this metric monitor?"
  description="Its open issue (if any) is resolved and the metric will no longer be watched."
  confirmLabel="Delete monitor"
  busy={deleteBusy}
  onConfirm={deleteMonitor}
  onCancel={() => (confirmDeleteMonitor = null)}
/>
