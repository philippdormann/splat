<script lang="ts">
  import { onMount } from "svelte";
  import { api, type CronMonitor, type CronCheckIn, type CronInput } from "$lib/api";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import * as Table from "$lib/components/ui/table/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Button from "$lib/components/button.svelte";
  import Input from "$lib/components/input.svelte";
  import Dialog from "$lib/components/Dialog.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import { toast } from "svelte-sonner";
  import { clock24h, formatInTimeZone } from "$lib/time";
  import { Timer, TriangleAlert, Plus, Pencil, Trash2, BellOff, Bell, History } from "lucide-svelte";

  export let projectId: string;
  export let navigate: (path: string) => void;

  let monitors: CronMonitor[] | null = null;
  let error = "";
  let formOpen = false;
  let editing: CronMonitor | null = null;
  let busy = false;
  let confirmDelete: CronMonitor | null = null;
  let confirmOpen = false;
  let deleting = false;
  let historyFor: number | null = null;
  let checkins: CronCheckIn[] = [];
  let mutingId: number | null = null;

  let form = {
    slug: "", name: "", scheduleType: "crontab", scheduleValue: "0 * * * *",
    timezone: "UTC", checkinMargin: "0", maxRuntime: "0",
    failureTolerance: "0", recoveryTolerance: "0",
  };
  let formSnapshot = JSON.stringify(form);

  $: monitorDirty = JSON.stringify(form) !== formSnapshot;
  $: monitorValid = form.slug.trim() !== "" && form.scheduleValue.trim() !== "";

  async function load() {
    try {
      monitors = await api.projectCrons(projectId);
      error = "";
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load monitors.";
      monitors = [];
    }
  }

  onMount(load);

  function openCreate() {
    editing = null;
    form = {
      slug: "", name: "", scheduleType: "crontab", scheduleValue: "0 * * * *",
      timezone: "UTC", checkinMargin: "0", maxRuntime: "0",
      failureTolerance: "0", recoveryTolerance: "0",
    };
    formSnapshot = JSON.stringify(form);
    formOpen = true;
  }

  function openEdit(m: CronMonitor) {
    editing = m;
    form = {
      slug: m.slug, name: m.name, scheduleType: m.scheduleType, scheduleValue: m.scheduleValue,
      timezone: m.timezone, checkinMargin: String(m.checkinMargin), maxRuntime: String(m.maxRuntime),
      failureTolerance: String(m.failureTolerance), recoveryTolerance: String(m.recoveryTolerance),
    };
    formSnapshot = JSON.stringify(form);
    formOpen = true;
  }

  function input(): CronInput {
    const num = (v: string) => {
      const n = Number(v);
      return Number.isFinite(n) && n > 0 ? Math.floor(n) : 0;
    };
    return {
      slug: form.slug.trim(), name: form.name.trim(),
      scheduleType: form.scheduleType, scheduleValue: form.scheduleValue.trim(),
      timezone: form.timezone.trim() || "UTC",
      checkinMargin: num(form.checkinMargin), maxRuntime: num(form.maxRuntime),
      failureTolerance: num(form.failureTolerance), recoveryTolerance: num(form.recoveryTolerance),
    };
  }

  async function save(e: Event) {
    e.preventDefault();
    if (busy || !monitorValid || (editing && !monitorDirty)) return;
    busy = true;
    try {
      const payload = input();
      if (editing) await api.updateCron(projectId, editing.id, payload);
      else await api.createCron(projectId, payload);
      formOpen = false;
      await load();
      toast.success(editing ? "Monitor updated." : "Monitor created.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save monitor.");
    } finally {
      busy = false;
    }
  }

  async function remove() {
    if (!confirmDelete) return;
    deleting = true;
    try {
      await api.deleteCron(projectId, confirmDelete.id);
      confirmDelete = null;
      confirmOpen = false;
      await load();
      toast.success("Monitor deleted.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not delete monitor.");
    } finally {
      deleting = false;
    }
  }

  async function toggleMute(m: CronMonitor) {
    if (mutingId !== null) return;
    mutingId = m.id;
    try {
      const muted = !!m.mutedUntil && new Date(m.mutedUntil).getTime() > Date.now();
      await api.muteCron(projectId, m.id, muted ? 0 : 60);
      await load();
      toast.success(muted ? "Monitor unmuted." : "Monitor muted for 60 minutes.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not update mute.");
    } finally {
      mutingId = null;
    }
  }

  async function toggleHistory(m: CronMonitor) {
    if (historyFor === m.id) {
      historyFor = null;
      return;
    }
    try {
      checkins = await api.cronCheckins(projectId, m.id, 20);
      historyFor = m.id;
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not load check-ins.");
    }
  }

  function formatNext(iso: string, tz: string): string {
    if (!iso) return "—";
    try {
      return formatInTimeZone(iso, tz, $clock24h);
    } catch {
      return iso;
    }
  }

  function statusClass(status: string): string {
    if (status === "ok") return "text-emerald-700 dark:text-emerald-400";
    if (status === "in_progress") return "text-sky-700 dark:text-sky-400";
    return "text-destructive";
  }
</script>

<div class="space-y-4">
  {#if error}
    <Alert.Root variant="destructive">
      <TriangleAlert />
      <Alert.Title>Couldn't load monitors</Alert.Title>
      <Alert.Description>{error}</Alert.Description>
    </Alert.Root>
  {/if}

  <Card.Root class="gap-0 overflow-hidden">
    <Card.Header class="flex-row items-center justify-between gap-3">
      <div>
        <Card.Title>Cron monitors</Card.Title>
        <Card.Description>
          Scheduled jobs send <span class="font-mono">check_in</span> envelope items. Next run is previewed in each monitor's timezone.
        </Card.Description>
      </div>
      <Button size="sm" on:click={openCreate}><Plus class="h-4 w-4" /> New monitor</Button>
    </Card.Header>
    <Card.Content class="px-2 sm:px-4">
      {#if monitors === null}
        <div class="space-y-2 py-4"><Skeleton class="h-12 w-full" /><Skeleton class="h-12 w-full" /></div>
      {:else if monitors.length === 0}
        <p class="py-6 text-center text-sm text-muted-foreground">
          No monitors yet. Add one, or let an SDK create it with its first check-in.
        </p>
      {:else}
        <Table.Root>
          <Table.Header>
            <Table.Row class="hover:bg-transparent">
              <Table.Head scope="col">Job</Table.Head>
              <Table.Head scope="col">Schedule</Table.Head>
              <Table.Head scope="col">Next run</Table.Head>
              <Table.Head scope="col">Environments</Table.Head>
              <Table.Head scope="col" class="text-right">Actions</Table.Head>
            </Table.Row>
          </Table.Header>
          <Table.Body>
            {#each monitors as m (m.id)}
              <Table.Row>
                <Table.Cell>
                  <div class="font-medium">{m.name || m.slug}</div>
                  <div class="font-mono text-xs text-muted-foreground">{m.slug}</div>
                </Table.Cell>
                <Table.Cell>
                  <div class="font-mono text-xs">{m.scheduleType}: {m.scheduleValue}</div>
                  <div class="text-xs text-muted-foreground">
                    {m.timezone} · grace {m.checkinMargin}m{m.maxRuntime ? ` · max ${m.maxRuntime}m` : ""}
                    {#if m.mutedUntil && new Date(m.mutedUntil).getTime() > Date.now()}
                      <span class="text-amber-700 dark:text-amber-400">· muted</span>
                    {/if}
                  </div>
                </Table.Cell>
                <Table.Cell class="text-xs tabular-nums">{formatNext(m.nextRunAt, m.timezone)}</Table.Cell>
                <Table.Cell>
                  {#if m.environments.length === 0}
                    <span class="text-xs text-muted-foreground">no check-ins</span>
                  {:else}
                    <div class="flex flex-wrap gap-1">
                      {#each m.environments as env}
                        <span class="rounded border border-border px-1.5 py-0.5 text-xs">
                          <span class={statusClass(env.status)}>{env.status}</span>
                          <span class="text-muted-foreground">{env.environment} · {formatNext(env.nextRunAt, m.timezone)}</span>
                          {#if env.issueId}
                            <button class="text-destructive underline" on:click={() => navigate(`/issues/${env.issueId}`)}>issue</button>
                          {/if}
                        </span>
                      {/each}
                    </div>
                  {/if}
                </Table.Cell>
                <Table.Cell>
                  <div class="flex justify-end gap-1">
                    <Button size="icon" variant="ghost" aria-label="Edit monitor" on:click={() => openEdit(m)}><Pencil class="h-4 w-4" /></Button>
                    <Button size="icon" variant="ghost" aria-label="History" on:click={() => toggleHistory(m)}><History class="h-4 w-4" /></Button>
                    <Button size="icon" variant="ghost" disabled={mutingId === m.id} aria-label={m.mutedUntil ? "Unmute monitor" : "Mute monitor"} on:click={() => toggleMute(m)}>
                      {#if m.mutedUntil && new Date(m.mutedUntil).getTime() > Date.now()}<BellOff class="h-4 w-4" />{:else}<Bell class="h-4 w-4" />{/if}
                    </Button>
                    <Button size="icon" variant="ghost" aria-label="Delete monitor" on:click={() => { confirmDelete = m; confirmOpen = true; }}><Trash2 class="h-4 w-4 text-destructive" /></Button>
                  </div>
                </Table.Cell>
              </Table.Row>
              {#if historyFor === m.id}
                <Table.Row class="hover:bg-transparent">
                  <Table.Cell colspan={5}>
                    {#if checkins.length === 0}
                      <p class="py-2 text-xs text-muted-foreground">No check-ins in the last 90 days.</p>
                    {:else}
                      <div class="space-y-1 py-1">
                        {#each checkins as c (c.id)}
                          <div class="flex items-center gap-3 text-xs">
                            <span class={statusClass(c.status)}>{c.status}</span>
                            <span class="text-muted-foreground">{c.environment}</span>
                            <span class="tabular-nums">{formatNext(c.receivedAt, m.timezone)}</span>
                            {#if c.durationSec > 0}<span class="text-muted-foreground">{c.durationSec.toFixed(1)}s</span>{/if}
                            <span class="truncate font-mono text-muted-foreground">{c.checkInId}</span>
                          </div>
                        {/each}
                      </div>
                    {/if}
                  </Table.Cell>
                </Table.Row>
              {/if}
            {/each}
          </Table.Body>
        </Table.Root>
      {/if}
    </Card.Content>
  </Card.Root>

  <p class="flex items-center gap-2 text-xs text-muted-foreground">
    <Timer class="h-3.5 w-3.5" />
    Failures, missed deadlines and overlong runs open ordinary issues that flow through your alert rules; a successful check-in resolves them.
  </p>
</div>

<Dialog bind:open={formOpen} title={editing ? "Edit monitor" : "New monitor"} onClose={() => (formOpen = false)}>
  <form on:submit={save} class="space-y-3">
    <div class="grid grid-cols-2 gap-3">
      <div class="space-y-1"><label class="text-xs" for="cron-slug">Slug</label><Input id="cron-slug" bind:value={form.slug} placeholder="nightly-backup" required /></div>
      <div class="space-y-1"><label class="text-xs" for="cron-name">Name</label><Input id="cron-name" bind:value={form.name} placeholder="Nightly backup" /></div>
      <div class="space-y-1">
        <label class="text-xs" for="cron-type">Schedule type</label>
        <select id="cron-type" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={form.scheduleType}>
          <option value="crontab">Crontab</option>
          <option value="interval">Interval</option>
        </select>
      </div>
      <div class="space-y-1"><label class="text-xs" for="cron-value">Schedule</label><Input id="cron-value" bind:value={form.scheduleValue} placeholder={form.scheduleType === "crontab" ? "0 2 * * *" : "1h"} required /></div>
      <div class="space-y-1"><label class="text-xs" for="cron-tz">Timezone</label><Input id="cron-tz" bind:value={form.timezone} placeholder="UTC" /></div>
      <div class="space-y-1"><label class="text-xs" for="cron-grace">Grace period (min)</label><Input id="cron-grace" type="number" bind:value={form.checkinMargin} /></div>
      <div class="space-y-1"><label class="text-xs" for="cron-max">Max runtime (min)</label><Input id="cron-max" type="number" bind:value={form.maxRuntime} /></div>
      <div class="space-y-1"><label class="text-xs" for="cron-fail">Failure tolerance</label><Input id="cron-fail" type="number" bind:value={form.failureTolerance} /></div>
      <div class="space-y-1"><label class="text-xs" for="cron-recover">Recovery tolerance</label><Input id="cron-recover" type="number" bind:value={form.recoveryTolerance} /></div>
    </div>
    <Button type="submit" size="sm" disabled={busy || !monitorValid || (!!editing && !monitorDirty)}>{busy ? "Saving…" : "Save monitor"}</Button>
  </form>
</Dialog>

<ConfirmDialog
  bind:open={confirmOpen}
  title="Delete monitor?"
  description={confirmDelete ? `${confirmDelete.name || confirmDelete.slug} and all its check-ins will be removed.` : ""}
  confirmLabel="Delete"
  busy={deleting}
  onConfirm={remove}
  onCancel={() => { confirmDelete = null; confirmOpen = false; }}
/>
