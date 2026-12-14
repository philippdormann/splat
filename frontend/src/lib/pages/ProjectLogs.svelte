<script lang="ts">
  import { onMount } from "svelte";
  import { api, type LogEntry } from "$lib/api";
  import { loadPersisted, savePersisted, isString } from "$lib/persisted";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import * as Empty from "$lib/components/ui/empty/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import DateTime from "$lib/components/DateTime.svelte";
  import { TriangleAlert, ScrollText } from "lucide-svelte";
  import SavedViews from "$lib/components/SavedViews.svelte";
  import { isPlainPrimaryClick } from "$lib/links";

  export let projectId: string;
  export let navigate: (path: string) => void;

  const LOG_LIMIT = 100;
  const levels = ["", "trace", "debug", "info", "warn", "error", "fatal"];
  let level = loadPersisted<string>("splat.projectLogs.level", "", isString);
  let environment = loadPersisted<string>("splat.projectLogs.environment", "", isString);
  let query = loadPersisted<string>("splat.projectLogs.query", "", isString);
  let attributes = loadPersisted<string>("splat.projectLogs.attributes", "", isString);
  $: savePersisted("splat.projectLogs.level", level);
  $: savePersisted("splat.projectLogs.environment", environment);
  $: savePersisted("splat.projectLogs.query", query);
  $: savePersisted("splat.projectLogs.attributes", attributes);
  let entries: LogEntry[] | null = null;
  let environments: string[] = [];
  let error = "";
  let busy = false;
  function attrText(v: unknown): string {
    return typeof v === "string" ? v : JSON.stringify(v);
  }

  // Remember environments seen in any load so the dropdown keeps its options
  // while an environment filter is active.
  function rememberEnvironments(list: LogEntry[]) {
    const seen = new Set(environments);
    for (const e of list) if (e.environment) seen.add(e.environment);
    environments = [...seen].sort();
  }

  async function load() {
    busy = true;
    error = "";
    try {
      entries = await api.projectLogs(projectId, {
        level: level || undefined,
        environment: environment || undefined,
        q: query.trim() || undefined,
        attributes: attributes.trim() || undefined,
        limit: LOG_LIMIT,
      });
      rememberEnvironments(entries);
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load logs.";
    } finally {
      busy = false;
    }
  }

  function search(e: Event) {
    e.preventDefault();
    load();
  }

  function applyView(filters: Record<string, string>) {
    level = filters.level ?? "";
    environment = filters.environment ?? "";
    query = filters.q ?? "";
    attributes = filters.attributes ?? filters.attr ?? "";
    load();
  }

  function levelClass(lvl: string): string {
    switch (lvl) {
      case "error":
      case "fatal":
        return "text-destructive";
      case "warn":
        return "text-amber-700 dark:text-amber-400";
      case "debug":
      case "trace":
        return "text-muted-foreground";
      default:
        return "text-green-700 dark:text-green-400";
    }
  }

  onMount(load);
</script>

<Card.Root class="gap-0">
  <Card.Header>
    <Card.Title>Logs</Card.Title>
    <Card.Description>Structured log records the SDKs send (<span class="font-mono">logger.info/warn/error…</span>). Newest first.</Card.Description>
  </Card.Header>
  <Card.Content>
  <div class="space-y-3">
    <SavedViews scope="logs" projectId={Number(projectId)} filters={{ level, environment, q: query.trim(), attributes: attributes.trim() }} apply={applyView} />
    <form on:submit={search} class="flex flex-wrap gap-2">
      <Input list="log-levels" bind:value={level} on:change={load} aria-label="Log level filter" placeholder="All levels" class="w-36" />
      <datalist id="log-levels">
        {#each levels.filter((l) => l) as l}<option value={l}></option>{/each}
      </datalist>
      <Input list="log-environments" bind:value={environment} on:change={load} aria-label="Environment filter" placeholder="All environments" class="w-40" />
      <datalist id="log-environments">
        {#each environments as env}<option value={env}></option>{/each}
      </datalist>
      <Input bind:value={query} aria-label="Search messages" placeholder="Search messages…" class="min-w-0 flex-1" />
      <Input bind:value={attributes} aria-label="Filter log attributes" placeholder="Attribute filter (e.g. service:api status>400 tags:[a,b])" class="min-w-0 flex-1" />
      <Button type="submit" size="sm" disabled={busy}>Search</Button>
    </form>
    {#if error}
      <Alert.Root variant="destructive">
        <TriangleAlert />
        <Alert.Title>Couldn't load logs</Alert.Title>
        <Alert.Description>{error}</Alert.Description>
      </Alert.Root>
    {:else if entries === null}
      <div class="space-y-2" role="status" aria-label="Loading logs">
        <Skeleton class="h-10 w-full" />
        <Skeleton class="h-10 w-full" />
        <Skeleton class="h-10 w-full" />
      </div>
    {:else if entries.length === 0}
      <Empty.Root class="border-0">
        <Empty.Header>
          <span class="bg-muted flex size-12 items-center justify-center rounded-xl">
            <ScrollText class="text-muted-foreground size-6" />
          </span>
          <Empty.Title>No log records</Empty.Title>
          <Empty.Description>Enable SDK logs (<span class="font-mono">enable_logs</span>) to see them here.</Empty.Description>
        </Empty.Header>
      </Empty.Root>
    {:else}
      <div class="divide-y divide-border rounded-md border border-border font-mono text-xs">
        {#each entries as e}
          <div class="flex flex-wrap items-baseline gap-x-2 gap-y-0.5 p-2">
            <span class="shrink-0 text-muted-foreground"><DateTime iso={e.timestamp} /></span>
            <span class="shrink-0 font-semibold uppercase {levelClass(e.level)}">{e.level}</span>
            <span class="min-w-0 flex-1 break-words font-sans">{e.message || "(empty)"}</span>
            {#if e.attributes && Object.keys(e.attributes).length}
              <div class="basis-full mt-1 flex flex-wrap gap-1">
                {#each Object.entries(e.attributes) as [k, v]}
                  <span class="rounded bg-muted px-1.5 py-0.5 text-[11px]">
                    <span class="font-semibold">{k}:</span>
                    <span class="whitespace-pre-wrap break-all">{attrText(v)}</span>
                  </span>
                {/each}
              </div>
            {/if}
            {#if e.traceId}
              <a href={`/projects/${projectId}/traces/${encodeURIComponent(e.traceId)}`} class="shrink-0 text-link hover:underline" on:click={(ev) => { if (isPlainPrimaryClick(ev)) { ev.preventDefault(); navigate(`/projects/${projectId}/traces/${encodeURIComponent(e.traceId)}`); } }} title="Open trace">trace:{e.traceId.slice(0, 8)}</a>
            {/if}
          </div>
        {/each}
      </div>
      {#if entries.length >= LOG_LIMIT}
        <p class="text-xs text-muted-foreground">Showing latest {LOG_LIMIT} — refine filters to narrow results.</p>
      {/if}
    {/if}
  </div>
  </Card.Content>
</Card.Root>
