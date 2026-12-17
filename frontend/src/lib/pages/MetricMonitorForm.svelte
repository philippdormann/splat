<script lang="ts">
  import type { MetricMonitorInput, MetricSummary } from "$lib/api";
  import Dialog from "$lib/components/Dialog.svelte";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import { aggregateLabel, formatMetricValue, metricAggregates, windowLabel } from "$lib/metrics";
  import { toast } from "svelte-sonner";

  export let initial: MetricMonitorInput;
  export let metrics: MetricSummary[];
  export let editingId: number | null = null;
  export let onClose: () => void;
  export let onSave: (input: MetricMonitorInput) => Promise<void>;

  const windowOptions = [5, 15, 30, 60, 120, 240, 1440];

  let form: MetricMonitorInput = { ...initial };
  let busy = false;
  let error = "";

  interface MetricChoice {
    name: string;
    type: MetricMonitorInput["metricType"];
    unit: string;
  }
  $: choices = (() => {
    const list: MetricChoice[] = metrics.map((m) => ({ name: m.name, type: m.type, unit: m.unit }));
    const current: MetricChoice = { name: form.metricName, type: form.metricType, unit: form.unit };
    if (form.metricName && !list.some((c) => c.name === current.name && c.type === current.type && c.unit === current.unit)) {
      list.unshift(current);
    }
    return list;
  })();
  $: metricKey = JSON.stringify({ name: form.metricName, type: form.metricType, unit: form.unit, anyUnit: form.anyUnit });

  function setMetric(key: string) {
    try {
      const c = JSON.parse(key) as MetricChoice & { anyUnit?: boolean };
      form.metricName = c.name;
      form.metricType = c.type;
      form.unit = c.unit;
      form.anyUnit = c.anyUnit ?? false;
      if (!metricAggregates[c.type]?.includes(form.aggregate)) {
        form.aggregate = metricAggregates[c.type][0];
      }
    } catch {
      toast.error("Could not select that metric.");
    }
  }

  $: summary = form.metricName
    ? `${aggregateLabel(form.aggregate)} of ${form.metricName} ${form.comparison} ${formatMetricValue(form.threshold)} over the last ${windowLabel(form.windowMinutes)}` +
      (form.environment ? ` in ${form.environment}` : "") +
      (form.groupBy ? ` grouped by ${form.groupBy}` : "") +
      (form.query ? ` with ${form.query}` : "")
    : "Pick a metric to preview the rule.";

  async function save(e: Event) {
    e.preventDefault();
    if (busy) return;
    error = "";
    if (!form.name.trim()) {
      error = "Give the monitor a name — it becomes the issue title.";
      return;
    }
    if (!form.metricName) {
      error = "Pick a metric to watch.";
      return;
    }
    if (!Number.isFinite(form.threshold)) {
      error = "Threshold must be a number (e.g. 1500).";
      return;
    }
    busy = true;
    try {
      await onSave({ ...form, name: form.name.trim(), metricName: form.metricName });
      onClose();
    } catch (err) {
      error = err instanceof Error ? err.message : "Could not save the monitor.";
    } finally {
      busy = false;
    }
  }
</script>

<Dialog open={true} title={editingId ? "Edit metric monitor" : "New metric monitor"} onClose={onClose}>
  <form on:submit={save} class="space-y-3">
    <div class="space-y-1">
      <label class="text-xs" for="monitor-name">Name</label>
      <Input id="monitor-name" bind:value={form.name} placeholder="Slow checkout" />
      <p class="text-xs text-muted-foreground">Shown in the issue title when the monitor breaches: “Metric monitor: {form.name || "…"}”.</p>
    </div>
    <div class="grid grid-cols-2 gap-3">
      <div class="space-y-1">
        <label class="text-xs" for="monitor-metric">Metric</label>
        <select
          id="monitor-metric"
          class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm"
          value={metricKey}
          on:change={(e) => setMetric(e.currentTarget.value)}
        >
          {#each choices as c}
            <option value={JSON.stringify({ name: c.name, type: c.type, unit: c.unit, anyUnit: false })}
              >{c.name} · {c.type}{#if c.unit} · {c.unit}{/if}</option
            >
          {/each}
          <option value={JSON.stringify({ name: form.metricName, type: form.metricType, unit: form.unit, anyUnit: true })}
            >{form.metricName || "…"} · any unit</option
          >
        </select>
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-aggregate">Aggregate</label>
        <select
          id="monitor-aggregate"
          class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm"
          bind:value={form.aggregate}
        >
          {#each metricAggregates[form.metricType] ?? [] as agg}<option value={agg}>{aggregateLabel(agg)}</option>{/each}
        </select>
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-comparison">Condition</label>
        <select
          id="monitor-comparison"
          class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm"
          bind:value={form.comparison}
        >
          <option value="above">above</option>
          <option value="below">below</option>
        </select>
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-threshold">Threshold</label>
        <Input id="monitor-threshold" type="number" step="any" bind:value={form.threshold} />
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-window">Window</label>
        <select
          id="monitor-window"
          class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm"
          bind:value={form.windowMinutes}
        >
          {#each windowOptions as w}<option value={w}>last {windowLabel(w)}</option>{/each}
        </select>
        <p class="text-xs text-muted-foreground">Read every minute for windows under 30m, then every 5–15m as the window grows.</p>
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-environment">Environment (blank = all)</label>
        <Input id="monitor-environment" bind:value={form.environment} placeholder="production" />
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-group">Group by attribute (blank = none)</label>
        <Input id="monitor-group" bind:value={form.groupBy} placeholder="carrier" />
      </div>
      <div class="space-y-1">
        <label class="text-xs" for="monitor-query">Attribute filter (blank = all)</label>
        <Input id="monitor-query" bind:value={form.query} placeholder="carrier:dhl" />
        <p class="text-xs text-muted-foreground">Same syntax as Logs, e.g. carrier:dhl status&gt;=400.</p>
      </div>
    </div>
    <p class="rounded-md bg-muted p-2 text-xs">Summary: {summary}. Breaching opens one issue; coming back under the line resolves it.</p>
    {#if error}
      <p class="text-xs text-destructive" role="alert">{error}</p>
    {/if}
    <div class="flex gap-2">
      <Button type="submit" size="sm" disabled={busy}>{busy ? "Saving…" : editingId ? "Save monitor" : "Create monitor"}</Button>
      <Button type="button" size="sm" variant="outline" on:click={onClose}>Cancel</Button>
    </div>
  </form>
</Dialog>
