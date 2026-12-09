<script lang="ts">
  import { formatLocal, formatUTC, formatRelative, now, clock24h } from "$lib/time";

  export let iso: string;
  export let cls = "";
  export let relative = false;
</script>

<time datetime={iso} class={cls} title={relative ? `${formatLocal(iso, $clock24h)} (local) · ${formatUTC(iso)}` : `${formatUTC(iso)} · ${formatRelative(iso, $now)}`}>{#if relative}{formatRelative(iso, $now)}<span class="sr-only"> ({formatLocal(iso, $clock24h)} local, {formatUTC(iso)})</span>{:else}{formatLocal(iso, $clock24h)} <span class="text-muted-foreground">local</span><span class="sr-only"> — {formatUTC(iso)}</span>{/if}</time>
