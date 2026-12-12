<script lang="ts">
  import { onMount } from "svelte";
  import { BookmarkPlus, Pencil, Trash2 } from "lucide-svelte";
  import { api, type SavedView, type SavedViewScope } from "$lib/api";
  import { loadPersisted, savePersisted } from "$lib/persisted";
  import Button from "$lib/components/button.svelte";
  import Dialog from "$lib/components/Dialog.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import { toast } from "svelte-sonner";

  export let scope: SavedViewScope;
  export let projectId: number | null = null;
  // Current page filters, used for saving/updating a view.
  export let filters: Record<string, string>;
  // Applies a view's filters to the page and reloads its list.
  export let apply: (filters: Record<string, string>) => void;

  // Views live in the database; only the chosen default is a local UI
  // preference. One key per scope+project keeps page defaults independent.
  const storageKey = `splat.savedView.${scope}.${projectId ?? "all"}`;
  const isViewID = (v: unknown): v is number | null =>
    v === null || (typeof v === "number" && Number.isInteger(v));

  let views: SavedView[] = [];
  let activeId: number | null = loadPersisted<number | null>(storageKey, null, isViewID);
  let loading = true;
  let loadError = "";
  let saveOpen = false;
  let editing: SavedView | null = null;
  let name = "";
  let shared = false;
  let busy = false;
  let pendingDelete: SavedView | null = null;

  $: active = views.find((v) => v.id === activeId) ?? null;
  $: modified = !!active && !sameFilters(active.filters, filters);
  $: hasFilters = Object.values(filters).some((v) => v !== "");
  $: canSaveView = !busy && name.trim().length >= 1 && name.trim().length <= 80 && !(editing && name.trim() === editing.name && shared === editing.shared && sameFilters(editing.filters, filters));

  function sameFilters(a: Record<string, string>, b: Record<string, string>): boolean {
    const keys = new Set([...Object.keys(a), ...Object.keys(b)]);
    for (const key of keys) {
      if ((a[key] ?? "") !== (b[key] ?? "")) return false;
    }
    return true;
  }

  async function refresh(): Promise<SavedView[]> {
    try {
      const res = await api.savedViews(scope, projectId);
      views = res.views;
      loadError = "";
      return views;
    } catch (e) {
      loadError = e instanceof Error ? e.message : "Couldn't load saved views.";
      return [];
    } finally {
      loading = false;
    }
  }

  onMount(async () => {
    const list = await refresh();
    if (activeId !== null) {
      const chosen = list.find((v) => v.id === activeId);
      if (chosen) apply(chosen.filters);
      else select(null); // Default view was deleted elsewhere.
    } else {
      try {
        const def = await api.savedViewDefault(scope, projectId ?? undefined);
        if (def?.id) {
          select(def.id);
          apply(def.filters);
        }
      } catch {
        // No server-side default; leave on custom filters.
      }
    }
  });

  function select(id: number | null) {
    activeId = id;
    savePersisted(storageKey, id);
  }

  function onSelect(e: Event) {
    const value = (e.currentTarget as HTMLSelectElement).value;
    const id = value ? Number(value) : null;
    select(id);
    if (id !== null) {
      const chosen = views.find((v) => v.id === id);
      if (chosen) apply(chosen.filters);
    }
  }

  function openCreate() {
    editing = null;
    name = "";
    shared = false;
    saveOpen = true;
  }

  function openEdit() {
    if (!active) return;
    editing = active;
    name = active.name;
    shared = active.shared;
    saveOpen = true;
  }

  async function save() {
    const label = name.trim();
    if (!label || label.length > 80) {
      toast.error("Enter a view name of 1–80 characters.");
      return;
    }
    busy = true;
    try {
      const input = { scope, projectId: projectId ?? undefined, name: label, filters, shared };
      const saved = editing
        ? await api.updateSavedView(editing.id, input)
        : await api.createSavedView(input);
      await refresh();
      select(saved.id);
      saveOpen = false;
      toast.success(editing ? "View updated." : "View saved as your default.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Couldn't save the view.");
    } finally {
      busy = false;
    }
  }

  async function confirmDelete() {
    if (!pendingDelete) return;
    busy = true;
    try {
      await api.deleteSavedView(pendingDelete.id);
      if (activeId === pendingDelete.id) select(null);
      await refresh();
      toast.success("View deleted.");
      pendingDelete = null;
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Couldn't delete the view.");
    } finally {
      busy = false;
    }
  }
</script>

<div class="flex flex-wrap items-center gap-2">
  <label class="text-muted-foreground text-xs" for="saved-view-{scope}">View</label>
  <select
    id="saved-view-{scope}"
    class="h-9 max-w-64 rounded-md border border-input bg-background px-2 text-sm"
    value={activeId ?? ""}
    disabled={loading}
    aria-label="Saved views"
    on:change={onSelect}
  >
    <option value="">{loading ? "Loading views…" : "Custom filters (default)"}</option>
    {#each views as v (v.id)}
      <option value={v.id}>{v.shared ? "Shared · " : ""}{v.name}{v.canEdit ? "" : ` · ${v.owner}`}</option>
    {/each}
  </select>

  <Button size="sm" variant="outline" on:click={openCreate} aria-label="Save the current filters as a named view">
    <BookmarkPlus class="size-3.5" /> Save view
  </Button>
  {#if active?.canEdit}
    <Button size="sm" variant="ghost" on:click={openEdit} aria-label="Rename or update this view with the current filters">
      <Pencil class="size-3.5" /> Update
    </Button>
    {#if active?.shared}
      <Button size="sm" variant="ghost" on:click={async () => { try { await api.setSavedViewDefault(active.id); toast.success("Set as default landing view."); } catch (e) { toast.error(e instanceof Error ? e.message : "Couldn't set default."); } }} aria-label="Set this shared view as the default landing view">
        <BookmarkPlus class="size-3.5" /> Set default
      </Button>
    {/if}
    <Button size="sm" variant="ghost" on:click={() => (pendingDelete = active)} aria-label="Delete this view">
      <Trash2 class="size-3.5" /> Delete
    </Button>
  {/if}
  {#if hasFilters}
    <Button size="sm" variant="ghost" on:click={() => apply({})}>Clear filters</Button>
  {/if}
  {#if modified}
    <span aria-live="polite" class="text-muted-foreground text-xs">Unsaved changes — update the view to keep them.</span>
  {/if}
  {#if loadError}
    <span role="alert" class="text-destructive text-xs">{loadError}</span>
  {/if}
</div>

<Dialog open={saveOpen} title={editing ? "Update saved view" : "Save current view"} onClose={() => { if (!busy) saveOpen = false; }}>
  <form class="space-y-3" on:submit|preventDefault={save}>
    <div class="space-y-1">
      <label class="text-sm" for="saved-view-name-{scope}">View name</label>
      <input
        id="saved-view-name-{scope}"
        class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm"
        bind:value={name}
        maxlength="80"
        placeholder="e.g. Unresolved timeouts"
      />
    </div>
    <label class="flex items-start gap-2 text-sm">
      <input type="checkbox" class="accent-primary mt-1" bind:checked={shared} />
      <span>
        Share with teammates
        <span class="text-muted-foreground block text-xs">Everyone who can open this page can use the view. Only you can edit or delete it.</span>
      </span>
    </label>
    <div class="flex justify-end gap-2">
      <Button variant="outline" size="sm" disabled={busy} on:click={() => (saveOpen = false)}>Cancel</Button>
      <Button type="submit" size="sm" disabled={!canSaveView}>{busy ? "Saving…" : editing ? "Update view" : "Save view"}</Button>
    </div>
  </form>
</Dialog>

<ConfirmDialog
  open={pendingDelete !== null}
  title="Delete saved view?"
  description={pendingDelete ? `“${pendingDelete.name}” will be removed for everyone who can see it.` : ""}
  confirmLabel="Delete view"
  busy={busy}
  onConfirm={confirmDelete}
  onCancel={() => { if (!busy) pendingDelete = null; }}
/>
