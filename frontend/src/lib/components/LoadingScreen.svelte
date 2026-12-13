<script lang="ts">
  import logoUrl from "$lib/assets/splat-long.png";

  let { label = "Loading…" }: { label?: string } = $props();
</script>

<div
  class="relative flex min-h-dvh flex-col items-center justify-center gap-8 overflow-hidden px-6"
  role="status"
  aria-live="polite"
>
  <div class="pointer-events-none absolute inset-0" aria-hidden="true">
    <div class="bg-primary/10 absolute top-1/2 left-1/2 size-72 -translate-x-1/2 -translate-y-1/2 rounded-full blur-3xl"></div>
  </div>

  <div class="relative flex flex-col items-center gap-6">
    <div class="relative">
      <div
        class="bg-primary/20 absolute top-1/2 left-1/2 h-12 w-48 -translate-x-1/2 -translate-y-1/2 animate-pulse rounded-full blur-2xl"
        aria-hidden="true"
      ></div>
      <img src={logoUrl} alt="Splat" width="544" height="160" class="relative h-11 w-auto object-contain" />
    </div>

    <div class="flex items-center gap-2.5">
      <svg class="text-primary size-4 animate-spin" viewBox="0 0 24 24" fill="none" aria-hidden="true">
        <circle class="opacity-20" cx="12" cy="12" r="9" stroke="currentColor" stroke-width="3" />
        <path d="M12 3a9 9 0 0 1 9 9" stroke="currentColor" stroke-width="3" stroke-linecap="round" />
      </svg>
      <span class="text-muted-foreground text-sm">{label}</span>
    </div>
  </div>
</div>
