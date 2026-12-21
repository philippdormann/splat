<script lang="ts">
  import { OctagonX, TriangleAlert, Info } from "lucide-svelte";
  import Badge from "$lib/components/badge.svelte";

  export let level: string;

  const map: Record<string, { variant: "destructive" | "secondary" | "outline"; icon: typeof Info; cls: string; iconOnly?: boolean }> = {
    error: { variant: "destructive", icon: OctagonX, cls: "" },
    fatal: { variant: "destructive", icon: OctagonX, cls: "" },
    // Warning is common in dense lists, so its badge is icon-only (the
    // level stays available to assistive tech via the sr-only text).
    warning: { variant: "outline", icon: TriangleAlert, cls: "border-amber-500 px-1.5 text-amber-700 dark:text-amber-400", iconOnly: true },
    info: { variant: "secondary", icon: Info, cls: "" },
    debug: { variant: "secondary", icon: Info, cls: "" },
  };
  $: entry = map[(level ?? "").toLowerCase()] ?? { variant: "secondary" as const, icon: Info, cls: "" };
</script>

<Badge variant={entry.variant} class={entry.cls}>
  <svelte:component this={entry.icon} class="h-3 w-3" />
  {#if entry.iconOnly}<span class="sr-only">{level}</span>{:else}{level}{/if}
</Badge>
