<script lang="ts">
  import * as Pagination from "$lib/components/ui/pagination/index.js";

  export let currentPage = 1;
  export let totalPages = 1;
  export let totalCount = 0;
  // A capped total is a lower bound: show "+" and never claim an exact end.
  export let totalCapped = false;
  export let perPage = 25;
  export let noun = "project";
  export let pluralNoun = "projects";
  export let disabled = false;
  export let onPageChange: (page: number) => void = () => {};

  $: countLabel = `${totalCapped ? `${totalCount}+` : totalCount} ${totalCount === 1 ? noun : pluralNoun}`;
  // A capped total would stop the pagination widget at a page we know can
  // still have data. Extend its internal count only while another page is
  // available; the label still shows the capped count.
  $: navCount = totalCapped && currentPage < totalPages ? totalPages * perPage : totalCount;
</script>

{#if totalPages > 1}
  <div class="mt-4 flex flex-col items-center gap-2">
    <Pagination.Root
      count={navCount}
      perPage={perPage}
      page={currentPage}
      onPageChange={(p: number) => { if (!disabled && p !== currentPage) onPageChange(p); }}
    >
      {#snippet children({ pages, currentPage: current }: { pages: { value: number; key: string; type: "page" | "ellipsis" }[]; currentPage: number })}
        <Pagination.Content>
          <Pagination.Item><Pagination.Previous /></Pagination.Item>
          {#each pages as pg (pg.key)}
            {#if pg.type === "ellipsis"}
              <Pagination.Item><Pagination.Ellipsis /></Pagination.Item>
            {:else}
              <Pagination.Item>
                <Pagination.Link page={pg} isActive={current === pg.value}>{pg.value}</Pagination.Link>
              </Pagination.Item>
            {/if}
          {/each}
          <Pagination.Item><Pagination.Next /></Pagination.Item>
        </Pagination.Content>
        <p class="mt-2 text-center text-sm text-muted-foreground tabular-nums">
          Page {currentPage} of {totalCapped ? `${totalPages}+` : totalPages} · {countLabel}
        </p>
      {/snippet}
    </Pagination.Root>
  </div>
{:else if totalCount > 0}
  <p class="mt-4 text-center text-sm text-muted-foreground tabular-nums">
    {countLabel}
  </p>
{/if}
