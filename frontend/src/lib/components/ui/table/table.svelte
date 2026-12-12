<script lang="ts">
  import { cn } from "$lib/utils";
  import type { Snippet } from "svelte";

  let {
    class: className = "",
    children,
    ...rest
  }: { class?: string; children?: Snippet } & Record<string, unknown> = $props();
</script>

<div data-slot="table-container" class="relative w-full overflow-x-auto" {...rest}>
  <table data-slot="table" class={cn("w-full caption-bottom text-sm", className)}>
    {@render children?.()}
  </table>
</div>
