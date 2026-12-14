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
  import { TriangleAlert, Activity } from "lucide-svelte";
  import { loadPersisted, savePersisted } from "$lib/persisted";
  import { queryParam, replaceQuery } from "$lib/urlquery";
  import { normalizePerformancePeriod } from "$lib/period";
  import { formatDuration as fmtDuration } from "$lib/time";
  import { isPlainPrimaryClick } from "$lib/links";

  export let projectId: string;
  export let navigate: (path: string) => void;

  const periods = [
    { value: "7d", label: "7D" },
    { value: "30d", label: "30D" },
    { value: "90d", label: "Last 90 days" },
  ];

  // Links and persisted views with period=all open on the 90-day window.
  let period = normalizePerformancePeriod(
    queryParam(window.location.search, "period") ??
      loadPersisted<string>("splat.projectTraces.period", "90d"),
  );
  $: savePersisted("splat.projectTraces.period", period);
  $: replaceQuery({ period });

  const perPage = 25;
  let page = 1;
  let data: CappedList<TraceTransaction> | null = null;
  let error = "";
  let loadedPeriod = period;
  let nplus: { period: string; items: any[] } | null = null;

  async function load(next: number) {
    error = "";
    try {
      data = await api.projectTraces(projectId, {
        limit: perPage,
        offset: (next - 1) * perPage,
        period,
      });
      page = next;
      void api.projectNPlusOne(projectId, period).then((r) => (nplus = r)).catch(() => (nplus = null));
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load traces.";
    }
  }

  onMount(() => { void load(1); });
  $: if (period !== loadedPeriod) {
    loadedPeriod = period;
    void load(1);
  }

  // A capped total is a lower bound, not a page count. Offer one more page
  // while full pages keep arriving; stop when a page comes back short.
  $: totalPages = data
    ? data.total_capped
      ? page + (data.items.length === perPage ? 1 : 0)
      : Math.max(1, Math.ceil(data.total_count / perPage))
    : 1;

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
          <a href={`/projects/${projectId}/traces/${encodeURIComponent(e.traceId)}`} class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left hover:bg-muted" on:click={(ev) => { if (isPlainPrimaryClick(ev)) { ev.preventDefault(); navigate(`/projects/${projectId}/traces/${encodeURIComponent(e.traceId)}`); } }}>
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
      <Tabs.Root bind:value={period}>
        <Tabs.List aria-label="Period">
          {#each periods as p}
            <Tabs.Trigger value={p.value}>{p.label}</Tabs.Trigger>
          {/each}
        </Tabs.List>
      </Tabs.Root>
    </div>
  </Card.Header>
  <Card.Content>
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
          <Empty.Title>No traces yet</Empty.Title>
          <Empty.Description>Enable SDK tracing (<span class="font-mono">traces_sample_rate</span>) to see them here.</Empty.Description>
        </Empty.Header>
      </Empty.Root>
    {:else}
      <div class="divide-y divide-border rounded-md border border-border text-sm">
        {#each data.items as t}
          <a href={`/projects/${projectId}/traces/${encodeURIComponent(t.traceId)}`} class="flex w-full flex-wrap items-center gap-x-3 gap-y-1 p-2 text-left hover:bg-muted" on:click={(ev) => { if (isPlainPrimaryClick(ev)) { ev.preventDefault(); navigate(`/projects/${projectId}/traces/${encodeURIComponent(t.traceId)}`); } }}>
            <span class="min-w-0 flex-1 truncate font-medium">{t.name || "(unlabeled transaction)"}</span>
            <span class="font-mono text-xs text-muted-foreground tabular-nums">{t.spanCount} spans · {fmtDuration(t.durationMs)}</span>
            {#if t.status}<span class="font-mono text-xs text-muted-foreground">{t.status}</span>{/if}
            <span class="font-mono text-xs text-muted-foreground"><DateTime iso={t.end} /></span>
          </a>
        {/each}
      </div>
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
  </Card.Content>
</Card.Root>
