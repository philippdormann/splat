<script lang="ts">
  import { now, formatRelative, formatLocal, formatUTC, clock24h } from "$lib/time";

  export let iso: string;
  export let cls = "";
</script>

<time datetime={iso} class={cls} title={`${formatLocal(iso, $clock24h)} (local) · ${formatUTC(iso)}`}>{formatRelative(iso, $now)}<span class="sr-only"> ({formatLocal(iso, $clock24h)} local, {formatUTC(iso)})</span></time>
