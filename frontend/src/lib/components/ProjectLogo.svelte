<script lang="ts">
  import PlatformIcon from "$lib/components/PlatformIcon.svelte";

  export let logo = "";
  export let platform = "";
  export let size = 28;

  // A stored URL can rot or point at a server that is down. Fall back to the
  // platform icon instead of leaving a broken image in the project list.
  let broken = false;
  $: if (logo) broken = false;
</script>

{#if logo && !broken}
  <img
    src={logo}
    alt="Project logo"
    width={size}
    height={size}
    style={`width:${size}px;height:${size}px`}
    class="shrink-0 rounded-md object-contain"
    on:error={() => (broken = true)}
  />
{:else}
  <PlatformIcon {platform} {size} />
{/if}
