<script lang="ts">
  import { api } from "$lib/api";
  import * as CardUI from "$lib/components/ui/card/index.js";
  import { clock24h, formatLocal, localeUses24h } from "$lib/time";
  import { toast } from "svelte-sonner";

  const options: { value: boolean | null; label: string; hint: string }[] = [
    { value: null, label: "Follow language", hint: "Use 24-hour or 12-hour from your browser language." },
    { value: true, label: "24-hour", hint: "For example 23:05." },
    { value: false, label: "12-hour", hint: "For example 11:05 PM." },
  ];

  let busy = false;

  // Fixed local time so the preview shows the format, not the viewer's clock.
  $: preview = formatLocal(new Date(2026, 9, 27, 23, 5).toISOString(), $clock24h);

  async function select(value: boolean | null) {
    if (busy || value === $clock24h) return;
    busy = true;
    try {
      const me = await api.saveMe({ clock24h: value });
      clock24h.set(me.clock24h ?? null);
      toast.success("Clock format saved.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not save your preference.");
    } finally {
      busy = false;
    }
  }
</script>

<div class="w-full space-y-4">
  <div>
    <h1 class="text-2xl font-semibold tracking-tight">Preferences</h1>
    <p class="text-muted-foreground mt-1 text-sm">Personal display settings for your account.</p>
  </div>

  <CardUI.Root class="gap-0">
    <CardUI.Header>
      <CardUI.Title>Clock format</CardUI.Title>
      <CardUI.Description>
        Applies to all timestamps. Your language currently implies {localeUses24h() ? "24-hour" : "12-hour"} time.
      </CardUI.Description>
    </CardUI.Header>
    <CardUI.Content>
      <div class="grid gap-2 md:grid-cols-3">
        {#each options as opt}
          <label class="flex cursor-pointer items-start gap-3 rounded-md border border-border p-3 hover:bg-muted/50">
            <input
              type="radio"
              name="clock24h"
              class="mt-0.5 accent-primary"
              checked={$clock24h === opt.value}
              disabled={busy}
              on:change={() => select(opt.value)}
            />
            <span class="space-y-0.5">
              <span class="block text-sm font-medium">{opt.label}</span>
              <span class="block text-xs text-muted-foreground">{opt.hint}</span>
            </span>
          </label>
        {/each}
      </div>
      <p class="mt-3 text-xs text-muted-foreground">Preview: <span class="font-mono text-foreground">{preview}</span></p>
    </CardUI.Content>
  </CardUI.Root>
</div>
