<script lang="ts">
  import MeterBar from "./MeterBar.svelte";

  // Horizontal ranked bars for long category labels (project names, exception
  // types): vertical x-axis labels overlap at these lengths, so each label
  // sits above its bar, truncates with a title tooltip, and the count stays
  // visible without hovering a chart tooltip. Items arrive ranked
  // (descending) from the API and are shown in that order.
  let {
    items = [],
    fill = "var(--primary)",
    emptyText = "No data in this range.",
  }: {
    items?: { label: string; value: number }[];
    fill?: string;
    emptyText?: string;
  } = $props();

  const max = $derived(Math.max(1, ...items.map((i) => i.value)));
</script>

{#if items.length}
  <ul class="space-y-3">
    {#each items as item, i (i)}
      <li>
        <div class="mb-1 flex items-baseline justify-between gap-2 text-sm">
          <span class="min-w-0 truncate" title={item.label}>{item.label}</span>
          <span class="text-muted-foreground shrink-0 tabular-nums">{item.value.toLocaleString()}</span>
        </div>
        <MeterBar
          value={item.value}
          {max}
          {fill}
          class="h-2.5"
          label={`${item.label}: ${item.value.toLocaleString()} of ${max.toLocaleString()} (top value)`}
        />
      </li>
    {/each}
  </ul>
{:else}
  <p class="text-muted-foreground text-sm">{emptyText}</p>
{/if}
