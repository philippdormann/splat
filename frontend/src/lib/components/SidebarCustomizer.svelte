<script lang="ts">
  import Dialog from "$lib/components/Dialog.svelte";
  import { EyeOff, Eye, GripVertical } from "lucide-svelte";
  import {
    hiddenSidebarProjects,
    hideSidebarProject,
    reorderSidebarProjects,
    setSidebarSort,
    showSidebarProject,
    sidebarSorts,
    visibleSidebarProjects,
    type SidebarPrefs,
    type SidebarProject,
    type SidebarSort,
  } from "$lib/sidebar";

  export let open = false;
  export let projects: SidebarProject[] = [];
  export let prefs: SidebarPrefs;
  export let onChange: (prefs: SidebarPrefs) => void = () => {};
  export let onClose: () => void = () => {};

  const sortLabels: Record<SidebarSort, string> = {
    manual: "Manual",
    name: "Name",
    activity: "Activity",
  };

  let dragged: number | null = null;

  $: shown = visibleSidebarProjects(projects, prefs);
  $: hidden = hiddenSidebarProjects(projects, prefs);

  function apply(next: SidebarPrefs) {
    onChange(next);
  }

  function dropOn(targetID: number) {
    if (dragged !== null) apply(reorderSidebarProjects(projects, prefs, dragged, targetID));
    dragged = null;
  }
</script>

<Dialog {open} title="Customize sidebar" {onClose}>
  <p class="text-muted-foreground mb-4 text-sm">Choose how projects appear in the sidebar. Changes are saved in this browser.</p>

  <div class="mb-4 flex flex-wrap items-center gap-2">
    <span class="text-muted-foreground text-xs font-bold uppercase tracking-widest">Sort</span>
    {#each sidebarSorts as sort}
      <button
        type="button"
        class="rounded-md border px-2.5 py-1 text-xs font-medium transition-colors {prefs.sort === sort
          ? 'bg-primary text-primary-foreground border-primary'
          : 'border-input hover:bg-muted'}"
        on:click={() => apply(setSidebarSort(projects, prefs, sort))}
      >{sortLabels[sort]}</button>
    {/each}
  </div>

  <div class="space-y-1" role="list" aria-label="Visible projects">
    <p class="text-muted-foreground mb-1 text-xs font-bold uppercase tracking-widest">Visible projects</p>
    {#each shown as p (p.id)}
      <div
        role="listitem"
        class="bg-muted/40 flex items-center gap-2 rounded-md border px-2 py-1.5 text-sm"
        draggable={prefs.sort === "manual"}
        on:dragstart={() => (dragged = p.id)}
        on:dragover|preventDefault
        on:drop={() => dropOn(p.id)}
        on:dragend={() => (dragged = null)}
      >
        <GripVertical class="text-muted-foreground size-4 shrink-0 {prefs.sort === 'manual' ? 'cursor-grab' : 'opacity-40'}" />
        <span class="min-w-0 flex-1 truncate">{p.name}</span>
        <button
          type="button"
          class="text-muted-foreground rounded-md p-1 hover:bg-background hover:text-foreground"
          title="Hide {p.name}"
          aria-label="Hide {p.name}"
          on:click={() => apply(hideSidebarProject(prefs, p.id))}
        ><EyeOff class="size-4" /></button>
      </div>
    {:else}
      <p class="text-muted-foreground text-sm">No visible projects.</p>
    {/each}
  </div>

  {#if hidden.length}
    <div class="mt-4 space-y-1">
      <p class="text-muted-foreground mb-1 text-xs font-bold uppercase tracking-widest">Hidden</p>
      {#each hidden as p (p.id)}
        <div class="flex items-center gap-2 rounded-md border px-2 py-1.5 text-sm">
          <span class="min-w-0 flex-1 truncate text-muted-foreground">{p.name}</span>
          <button
            type="button"
            class="text-muted-foreground rounded-md p-1 hover:bg-muted hover:text-foreground"
            title="Show {p.name}"
            aria-label="Show {p.name}"
            on:click={() => apply(showSidebarProject(prefs, p.id))}
          ><Eye class="size-4" /></button>
        </div>
      {/each}
    </div>
  {/if}

  <p class="text-muted-foreground mt-4 text-xs">Drag a project onto another to reorder it. New projects appear at the end.</p>
</Dialog>
