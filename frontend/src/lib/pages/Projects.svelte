<script lang="ts">
  import { onMount } from "svelte";
  import { api, type Platform, type ProjectListItem, type ProjectsPage } from "$lib/api";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import * as Empty from "$lib/components/ui/empty/index.js";
  import * as Table from "$lib/components/ui/table/index.js";
  import * as DropdownMenu from "$lib/components/ui/dropdown-menu/index.js";
  import { Root as Checkbox } from "$lib/components/ui/checkbox/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import ProjectLogo from "$lib/components/ProjectLogo.svelte";
  import TrendSparkline from "$lib/components/TrendSparkline.svelte";
  import DeleteProjectsDialog from "$lib/components/DeleteProjectsDialog.svelte";
  import TablePagination from "$lib/components/TablePagination.svelte";
  import { toast } from "svelte-sonner";
  import { loadPersisted, savePersisted, isString, isStringIn } from "$lib/persisted";
  import { toggleCheckboxSelection, applyCheckboxState } from "$lib/selection";
  import { isPlainPrimaryClick } from "$lib/links";
  import { now, formatRelative } from "$lib/time";
  import { FolderOpen, Plus, Trash2, MoreVertical, Search, TriangleAlert, LoaderCircle, ArrowUpDown } from "lucide-svelte";

  export let navigate: (path: string) => void;

  const PER_PAGE = 25;

  let items: ProjectListItem[] = [];
  let totalCount = 0;
  let totalPages = 1;
  let page = 1;
  const seenOptions = [
    { value: "", label: "Any activity" },
    { value: "24h", label: "Issue seen in 24h" },
    { value: "7d", label: "Issue seen in 7 days" },
    { value: "30d", label: "Issue seen in 30 days" },
    { value: "90d", label: "Issue seen in 90 days" },
  ];
  const seenValues = seenOptions.map((o) => o.value);

  let query = loadPersisted<string>("splat.projects.query", "", isString);
  let platform = loadPersisted<string>("splat.projects.platform", "", isString);
  let seen = loadPersisted<string>("splat.projects.seen", "", isStringIn(seenValues));
  let platforms: Platform[] = [];
  $: savePersisted("splat.projects.query", query);
  $: savePersisted("splat.projects.platform", platform);
  $: savePersisted("splat.projects.seen", seen);
  let queryTimer: ReturnType<typeof setTimeout> | null = null;
  let loading = true;
  let error = "";
  let busy = false;
  let selected: Set<number> = new Set();
  // Last plain-clicked row: Shift+click extends the selection from here.
  let anchorId: number | null = null;
  // Shift state captured on the way down to the row checkbox, whose
  // onCheckedChange callback carries no event of its own.
  let rowShiftKey = false;
  // Drag-paint state (see Issues list): pointerdown applies manually and
  // the following click is stopped in capture before it reaches the
  // checkbox button; keyboard activation (detail 0) is untouched.
  let paintValue: boolean | null = null;
  let suppressPaintClick = false;
  let pendingDelete: ProjectListItem | null = null;
  let deleteOpen = false;

  $: allSelected = items.length > 0 && items.every((p) => selected.has(p.id));
  $: someSelected = items.some((p) => selected.has(p.id));
  $: shown = items.filter((p) => selected.size === 0 || true);

  async function load(resetPage = false) {
    if (resetPage) page = 1;
    loading = true;
    error = "";
    try {
      const res: ProjectsPage = await api.projects({
        page,
        perPage: PER_PAGE,
        query: query.trim() || undefined,
        platform: platform || undefined,
        seen: seen || undefined,
        statsPeriod: "24h",
      });
      items = res.items;
      totalCount = res.total_count;
      totalPages = res.total_pages;
      page = res.page;
      // Drop selections for rows no longer on screen.
      const ids = new Set(items.map((p) => p.id));
      selected = new Set([...selected].filter((id) => ids.has(id)));
      anchorId = null;
      paintValue = null;
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load projects.";
    } finally {
      loading = false;
    }
  }

  function onSearchInput() {
    if (queryTimer) clearTimeout(queryTimer);
    queryTimer = setTimeout(() => load(true), 300);
  }

  function toggleAll(checked: boolean) {
    anchorId = null;
    if (checked) selected = new Set(items.map((p) => p.id));
    else selected = new Set();
  }

  function paintStart(e: PointerEvent, id: number) {
    if (e.button !== 0 || (e.pointerType !== "mouse" && e.pointerType !== "pen")) return;
    const targetChecked = !selected.has(id);
    paintValue = targetChecked;
    suppressPaintClick = true;
    if (e.shiftKey) {
      const result = toggleCheckboxSelection({
        selected,
        visibleIds: items.map((p) => p.id),
        anchorId,
        targetId: id,
        checked: targetChecked,
        shiftKey: true,
      });
      selected = result.selected;
      anchorId = result.anchorId;
    } else {
      selected = applyCheckboxState(selected, id, targetChecked);
      anchorId = id;
    }
    e.preventDefault();
  }

  function paintEnter(id: number) {
    if (paintValue === null) return;
    if (selected.has(id) !== paintValue) selected = applyCheckboxState(selected, id, paintValue);
  }

  function paintEnd() {
    paintValue = null;
  }

  function toggleOne(id: number, checked: boolean) {
    const result = toggleCheckboxSelection({
      selected,
      visibleIds: items.map((p) => p.id),
      anchorId,
      targetId: id,
      checked,
      shiftKey: rowShiftKey,
    });
    rowShiftKey = false;
    selected = result.selected;
    anchorId = result.anchorId;
  }

  type Health = "critical" | "rising" | "quiet";
  function healthOf(p: ProjectListItem): Health {
    const s = p.stats;
    if (!s) return "quiet";
    if (s.fatal_issues > 0) return "critical";
    if ((s.new_issues.previous ?? 0) !== null && s.new_issues.current > (s.new_issues.previous ?? 0)) return "rising";
    return "quiet";
  }
  function healthLabel(h: Health): string {
    return h === "critical" ? "critical" : h === "rising" ? "rising" : "quiet";
  }
  function compact(n: number): string {
    if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
    if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
    return String(n);
  }
  function deltaText(current: number, previous: number): { text: string; bad: boolean } {
    const d = current - previous;
    if (d === 0) return { text: "±0", bad: false };
    return { text: d > 0 ? `+${compact(d)}` : `−${compact(-d)}`, bad: d > 0 };
  }
  async function confirmDelete() {
    const ids = pendingDelete ? [pendingDelete.id] : [...selected];
    if (ids.length === 0) return;
    deleteOpen = false;
    busy = true;
    // Optimistic removal for immediate feedback.
    const wasBulk = !pendingDelete;
    items = items.filter((p) => !ids.includes(p.id));
    pendingDelete = null;
    const failed: number[] = [];
    let firstError = "";
    for (const id of ids) {
      try {
        await api.deleteProject(id);
      } catch (e) {
        failed.push(id);
        if (!firstError) firstError = e instanceof Error ? e.message : "Delete failed.";
      }
    }
    const deletedCount = ids.length - failed.length;
    if (failed.length === 0) {
      toast.success(ids.length === 1 ? "Project deleted." : `${ids.length} projects deleted.`);
      if (wasBulk) selected = new Set();
    } else {
      // Earlier deletes already happened server-side - report the split
      // honestly instead of pretending a rollback restored them.
      if (wasBulk) selected = new Set([...selected].filter((id) => failed.includes(id)));
      toast.error(
        deletedCount > 0
          ? `${deletedCount} deleted, ${failed.length} failed: ${firstError}`
          : firstError || "Delete failed.",
      );
    }
    await load();
    if (items.length === 0 && page > 1) await load();
    busy = false;
  }

  onMount(() => {
    load(true);
    api.platforms().then((list) => (platforms = list)).catch(() => {});
  });
</script>

<svelte:window on:pointerup={paintEnd} on:pointercancel={paintEnd} />

<div class="flex h-full w-full flex-col space-y-4">
  <div class="flex flex-wrap items-end justify-between gap-3">
    <div>
      <h1 class="text-2xl font-semibold tracking-tight">Projects</h1>
      <p class="text-muted-foreground mt-1 text-sm">
        {#if loading}Loading…{:else if totalCount === 0}Nothing here yet{:else}{totalCount} project{totalCount === 1 ? "" : "s"}{/if}
      </p>
    </div>
    <Button size="sm" on:click={() => navigate("/projects/new")}><Plus class="mr-1 size-4" /> New project</Button>
  </div>

  <div class="flex flex-wrap items-center gap-2">
    <div class="relative w-full max-w-sm">
      <Search class="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
      <Input bind:value={query} on:input={onSearchInput} placeholder="Search projects…" autocomplete="off" class="pl-8" />
    </div>
    <select class="h-9 rounded-md border border-input bg-background px-2 text-sm" bind:value={platform} on:change={() => load(true)} aria-label="Platform filter">
      <option value="">All platforms</option>
      {#each platforms as p (p.id)}
        <option value={p.id}>{p.label}</option>
      {/each}
    </select>
    <select class="h-9 rounded-md border border-input bg-background px-2 text-sm" bind:value={seen} on:change={() => load(true)} aria-label="Activity filter">
      {#each seenOptions as o}
        <option value={o.value}>{o.label}</option>
      {/each}
    </select>
  </div>

  {#if selected.size > 0}
    <div class="flex items-center justify-end gap-2">
      <span class="text-sm text-muted-foreground">{selected.size} selected</span>
      <Button
        size="sm"
        variant="destructive"
        disabled={busy}
        on:click={() => { pendingDelete = null; deleteOpen = true; }}
      ><Trash2 class="mr-1 size-3" /> Delete</Button>
    </div>
  {/if}

  {#if error}
    <Alert.Root variant="destructive">
      <TriangleAlert />
      <Alert.Title>Couldn't load projects</Alert.Title>
      <Alert.Description>{error}</Alert.Description>
    </Alert.Root>
  {:else if loading && items.length === 0}
    <div class="overflow-hidden rounded-lg border">
      {#each Array(5) as _}
        <div class="flex items-center gap-4 border-b px-4 py-4 last:border-b-0">
          <Skeleton class="size-4" />
          <Skeleton class="size-7 rounded-md" />
          <div class="flex-[3] space-y-2"><Skeleton class="h-4 w-32" /><Skeleton class="h-3 w-24" /></div>
          <Skeleton class="hidden h-4 w-20 sm:block" />
          <Skeleton class="hidden h-4 w-24 md:block" />
        </div>
      {/each}
    </div>
  {:else if items.length === 0}
    <div class="flex flex-1 flex-col items-center justify-center py-16 text-center">
      <FolderOpen class="text-muted-foreground mb-4 size-12" />
      {#if query.trim() || platform || seen}
        <p class="text-muted-foreground">No projects match the current filters.</p>
      {:else}
        <p class="text-muted-foreground">No projects yet.</p>
        <p class="text-muted-foreground text-sm">Create one to get a DSN and setup snippet.</p>
        <Button class="mt-4" on:click={() => navigate("/projects/new")}><Plus class="mr-2 size-4" /> New project</Button>
      {/if}
    </div>
  {:else}
    <div class="flex-1 overflow-hidden rounded-lg border" role="table" aria-label="Projects">
      <div role="row" class="flex items-center gap-4 border-b bg-muted/50 px-4 py-3 text-xs font-bold uppercase tracking-widest text-muted-foreground">
        <span role="columnheader" aria-label="Select">
          <Checkbox
            checked={allSelected}
            indeterminate={!allSelected && someSelected}
            onCheckedChange={(c: boolean | "indeterminate") => toggleAll(c === true)}
            aria-label="Select all projects"
          />
        </span>
        <span class="w-7 shrink-0" aria-hidden="true"></span>
        <span role="columnheader" class="min-w-0 flex-[3]">Project</span>
        <span role="columnheader" class="hidden w-20 shrink-0 text-right sm:block">Issues</span>
        <span role="columnheader" class="hidden w-24 shrink-0 text-right md:block">Events 24h</span>
        <span role="columnheader" class="hidden w-20 shrink-0 text-right lg:block">Total</span>
        <span role="columnheader" class="hidden min-w-28 flex-[2] pl-6 lg:block">Issue activity</span>
        <span role="columnheader" class="hidden w-28 shrink-0 text-right xl:block">Created</span>
        <span class="w-8"></span>
      </div>
      <div role="rowgroup" class={paintValue !== null ? "select-none" : ""}>
        {#each items as p (p.id)}
          {@const h = healthOf(p)}
          {@const d = p.stats ? deltaText(p.stats.events.current, p.stats.events.previous) : null}
          <div role="row" class="group flex items-center gap-4 border-b px-4 py-4 transition-colors last:border-b-0 hover:bg-muted/30">
            <!-- Capture-only Shift/paint tracking for the checkbox inside; the span itself is not interactive. -->
            <!-- svelte-ignore a11y_click_events_have_key_events a11y_interactive_supports_focus -->
            <span
              role="cell"
              on:pointerdown|capture={(e) => paintStart(e, p.id)}
              on:pointerenter={() => paintEnter(p.id)}
              on:click|capture={(e) => { if (suppressPaintClick && e.detail > 0) { suppressPaintClick = false; e.preventDefault(); e.stopPropagation(); return; } rowShiftKey = e.shiftKey; }}
            >
              <Checkbox
                checked={selected.has(p.id)}
                onCheckedChange={(c: boolean | "indeterminate") => toggleOne(p.id, c === true)}
                aria-label={`Select ${p.name}`}
                title="Shift+click or drag across checkboxes to select a range"
              />
            </span>
            <span role="cell" class="shrink-0"><ProjectLogo logo={p.logo ?? ""} platform={p.platform ?? ""} size={28} /></span>
            <div role="cell" class="min-w-0 flex-[3]">
              <a
                href={`/projects/${p.id}`}
                class="block min-w-0 text-left transition-colors group-hover:text-link"
                on:click={(e) => { if (isPlainPrimaryClick(e)) { e.preventDefault(); navigate(`/projects/${p.id}`); } }}
              >
                <div class="truncate text-base font-semibold">{p.name}</div>
                <div class="truncate font-mono text-xs text-muted-foreground">{p.slug}</div>
              </a>
            </div>
            <div role="cell" class="hidden w-20 shrink-0 text-right sm:block">
              {#if p.stats}
                <div class={`text-sm font-medium tabular-nums ${p.stats.open_issues === 0 ? "text-muted-foreground" : ""}`}>
                  {compact(p.stats.open_issues)}
                </div>
                {#if p.stats.fatal_issues > 0}
                  <div class="text-xs font-medium tabular-nums text-red-600 dark:text-red-400">
                    {p.stats.fatal_issues} fatal
                  </div>
                {/if}
              {:else}<span class="text-sm text-muted-foreground">–</span>{/if}
            </div>
            <div role="cell" class="hidden w-24 shrink-0 text-right md:block">
              {#if p.stats}
                <div class={`text-sm font-medium tabular-nums ${p.stats.events.current === 0 ? "text-muted-foreground" : ""}`} title={String(p.stats.events.current)}>
                  {compact(p.stats.events.current)}<span class="sr-only"> events</span>
                </div>
                {#if d}<div class={`text-xs tabular-nums ${d.bad ? "text-red-600 dark:text-red-400" : "text-muted-foreground"}`}>{d.text}</div>{/if}
              {:else}<span class="text-sm text-muted-foreground">–</span>{/if}
            </div>
            <div role="cell" class="hidden w-20 shrink-0 text-right lg:block">
              {#if p.stats}
                <span class="text-sm tabular-nums text-muted-foreground" title={String(p.stats.total_events)}>{compact(p.stats.total_events)}<span class="sr-only"> total events</span></span>
              {:else}<span class="text-sm text-muted-foreground">–</span>{/if}
            </div>
            <div role="cell" class="hidden min-w-28 flex-[2] pl-6 lg:block">
              {#if p.stats}<TrendSparkline trend={p.stats.trend} health={h} label={`Issue activity: ${healthLabel(h)}`} />{/if}
            </div>
            <div role="cell" class="hidden w-28 shrink-0 text-right xl:block">
              <span class="text-sm text-muted-foreground">{p.createdAt ? formatRelative(p.createdAt, $now) : "—"}</span>
            </div>
            <span role="cell"><DropdownMenu.Root>
              <DropdownMenu.Trigger class="flex size-8 items-center justify-center rounded-md hover:bg-muted" aria-label={`Actions for ${p.name}`}>
                <MoreVertical class="size-4" />
              </DropdownMenu.Trigger>
              <DropdownMenu.Content align="end">
                <DropdownMenu.Item variant="destructive" onSelect={() => { pendingDelete = p; deleteOpen = true; }}>
                  <Trash2 class="mr-2 size-4" /> Delete
                </DropdownMenu.Item>
              </DropdownMenu.Content>
            </DropdownMenu.Root></span>
          </div>
        {/each}
      </div>
    </div>
  {/if}

  {#if !loading && !error}
    <TablePagination
      currentPage={page}
      {totalPages}
      {totalCount}
      perPage={PER_PAGE}
      disabled={busy}
      onPageChange={(p) => { page = p; load(); }}
    />
  {/if}

  {#if busy}
    <div class="fixed inset-0 flex items-center justify-center bg-background/50">
      <LoaderCircle class="size-8 animate-spin text-link" />
    </div>
  {/if}

  <DeleteProjectsDialog
    open={deleteOpen}
    count={selected.size}
    targetName={pendingDelete?.name}
    busy={busy}
    onConfirm={confirmDelete}
    onCancel={() => { deleteOpen = false; pendingDelete = null; }}
  />
</div>
