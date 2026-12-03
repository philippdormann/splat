<script lang="ts">
  import type { Platform } from "$lib/api";
  import PlatformIcon from "$lib/components/PlatformIcon.svelte";
  import { cn } from "$lib/utils";

  export let platforms: Platform[] = [];
  export let value = "";
  export let disabled = false;
  export let onSelect: (id: string) => void = () => {};

  function onKeydown(event: KeyboardEvent, index: number) {
    const keys = ["ArrowRight", "ArrowDown", "ArrowLeft", "ArrowUp"];
    if (!keys.includes(event.key)) return;
    event.preventDefault();
    const group = (event.currentTarget as HTMLElement).parentElement;
    const buttons = Array.from(group?.querySelectorAll<HTMLButtonElement>('button[role="radio"]') ?? []);
    if (!buttons.length) return;
    const step = event.key === "ArrowRight" || event.key === "ArrowDown" ? 1 : -1;
    const next = (index + step + buttons.length) % buttons.length;
    onSelect(platforms[next].id);
    buttons[next].focus();
  }
</script>

<div class="grid grid-cols-2 gap-2 sm:grid-cols-3" role="radiogroup" aria-label="Platform">
  {#each platforms as p, index}
    <button
      type="button"
      role="radio"
      aria-checked={value === p.id}
      tabindex={value === p.id || (!value && index === 0) ? 0 : -1}
      {disabled}
      on:click={() => onSelect(p.id)}
      on:keydown={(e) => onKeydown(e, index)}
      class={cn(
        "flex flex-col items-center gap-2 rounded-lg border p-4 text-center transition-colors",
        "hover:border-primary hover:bg-muted",
        "disabled:cursor-not-allowed disabled:opacity-50",
        value === p.id ? "border-primary bg-muted ring-1 ring-primary" : "border-border bg-card",
      )}
    >
      <PlatformIcon platform={p.id} language={p.language} size={28} />
      <span class="text-xs font-medium leading-tight">{p.label}</span>
    </button>
  {/each}
</div>
