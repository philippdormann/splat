<script lang="ts">
  import { onMount } from "svelte";
  import { api, type MCPConnection, type MCPConnections } from "$lib/api";
  import * as CardUI from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import Dialog from "$lib/components/Dialog.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import { toast } from "svelte-sonner";
  import { Bot, Copy, TriangleAlert } from "lucide-svelte";

  export let navigate: (to: string) => void;

  let data: MCPConnections | null = null;
  let error = "";
  let busy = "";
  let showNew = false;
  let newName = "";
  let newScopes: string[] = ["read"];
  let projects: { id: number; name: string }[] = [];
  let restrictProjects = false;
  let selectedProjectIds: number[] = [];
  let freshToken = "";
  let copied = false;
  let toDisconnect: MCPConnection | null = null;

  async function load() {
    try {
      data = await api.mcpConnections();
      projects = await api.projects();
    } catch (e) {
      error = e instanceof Error ? e.message : "Could not load connected assistants.";
    }
  }

  onMount(load);

  function toggleScope(scope: string) {
    newScopes = newScopes.includes(scope)
      ? newScopes.filter((s) => s !== scope)
      : [...newScopes, scope];
  }

  function toggleProject(id: number) {
    selectedProjectIds = selectedProjectIds.includes(id)
      ? selectedProjectIds.filter((p) => p !== id)
      : [...selectedProjectIds, id];
  }

  function projectName(id: number): string {
    return projects.find((p) => p.id === id)?.name ?? `#${id}`;
  }

  function projectScopeLabel(c: MCPConnection): string {
    const ids = c.projectIds ?? (c.projectId != null ? [c.projectId] : null);
    if (!ids || ids.length === 0) return "all projects";
    return ids.map(projectName).join(", ");
  }

  async function connect(e: Event) {
    e.preventDefault();
    if (!newName.trim()) return;
    busy = "connect";
    try {
      const created = await api.createMCPConnection({
        name: newName.trim(),
        scopes: newScopes,
        projectIds: restrictProjects ? selectedProjectIds : null,
      });
      freshToken = created.token ?? "";
      newName = "";
      newScopes = ["read"];
      restrictProjects = false;
      selectedProjectIds = [];
      showNew = false;
      await load();
      toast.success("Assistant connected — copy the token now, it will never be shown again.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not connect assistant.");
    } finally {
      busy = "";
    }
  }

  async function copyToken() {
    try {
      await navigator.clipboard.writeText(freshToken);
      copied = true;
      toast.success("Token copied to clipboard.");
      setTimeout(() => (copied = false), 2000);
    } catch {
      // Clipboard unavailable: the token stays visible to copy manually.
      toast.info("Copy the token below.", { description: freshToken });
    }
  }

  async function disconnect() {
    if (!toDisconnect) return;
    const target = toDisconnect;
    busy = "disconnect";
    try {
      await api.disconnectMCPConnection(target.id);
      toDisconnect = null;
      await load();
      toast.success(`${target.name} disconnected. Its token stopped working immediately.`);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not disconnect assistant.");
    } finally {
      busy = "";
    }
  }

  function relTime(iso?: string): string {
    if (!iso) return "never used";
    const d = Date.now() - new Date(iso).getTime();
    if (d < 60000) return "just now";
    if (d < 3600000) return `${Math.round(d / 60000)}m ago`;
    if (d < 86400000) return `${Math.round(d / 3600000)}h ago`;
    return `${Math.round(d / 86400000)}d ago`;
  }
</script>

<div class="mx-auto w-full max-w-2xl space-y-4">
  <div>
    <h1 class="text-lg font-semibold">Connected assistants</h1>
    <p class="text-sm text-muted-foreground">AI clients that can talk to this Splat instance on your behalf.</p>
  </div>

  {#if error}
    <Alert.Root variant="destructive">
      <TriangleAlert />
      <Alert.Title>Could not load assistants</Alert.Title>
      <Alert.Description>{error}</Alert.Description>
    </Alert.Root>
  {:else if !data}
    <p class="text-sm text-muted-foreground">Loading…</p>
  {:else}
    {#if freshToken}
      <CardUI.Root class="gap-0">
        <CardUI.Header>
          <CardUI.Title class="flex items-center gap-2"><Copy class="size-4" /> Copy this token now</CardUI.Title>
          <Alert.Root class="mt-2">
            <Alert.Description>Shown once — store it in your assistant's MCP configuration. Only a hash is kept on the server.</Alert.Description>
          </Alert.Root>
        </CardUI.Header>
        <CardUI.Content>
          <code class="block overflow-x-auto rounded-md bg-muted p-2 font-mono text-xs">{freshToken}</code>
          <div class="mt-3 flex gap-2">
            <Button size="sm" variant="outline" on:click={copyToken}>{copied ? "Copied" : "Copy token"}</Button>
            <Button size="sm" variant="outline" on:click={() => (freshToken = "")}>Done</Button>
          </div>
        </CardUI.Content>
      </CardUI.Root>
    {/if}

    {#if !data.enabled}
      <Alert.Root>
        <TriangleAlert />
        <Alert.Title>MCP is disabled on this instance</Alert.Title>
        <Alert.Description>
          The endpoint returns 404 until an admin enables it under Settings → MCP. You can prepare a token now; it will work as soon as MCP is enabled.
          {#if data.endpoint}Endpoint: <code class="font-mono">{data.endpoint}</code>{/if}
        </Alert.Description>
      </Alert.Root>
    {/if}

    <CardUI.Root class="gap-0">
      <CardUI.Header class="flex-row items-start justify-between gap-2">
        <div>
          <CardUI.Title class="flex items-center gap-2"><Bot class="size-4" /> Assistants</CardUI.Title>
          <CardUI.Description>
            Add <code class="font-mono">{data.endpoint}</code> as a remote MCP server in your assistant and send it the token as a Bearer credential.
            Read scope answers questions; write scope also allows triage actions. Tools use your project grants.
          </CardUI.Description>
        </div>
        <Button size="sm" class="shrink-0" on:click={() => (showNew = true)}>Connect assistant</Button>
      </CardUI.Header>
      <CardUI.Content>
        {#if data.connections.length === 0}
          <div class="space-y-2">
            <p class="text-xs text-muted-foreground">No assistants connected yet. Approve one to let it query Splat for you.</p>
            <Button size="sm" variant="outline" on:click={() => (showNew = true)}>Connect your first assistant</Button>
          </div>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each data.connections as c (c.id)}
              <div class="flex flex-wrap items-center justify-between gap-2 p-2 text-xs">
                <span>
                  <span class="font-medium">{c.name}</span>
                  <span class="block font-mono text-muted-foreground">{c.prefix}… · {c.scopes.join(", ")} · {projectScopeLabel(c)} · created {relTime(c.createdAt)} · used {relTime(c.lastUsedAt)}</span>
                </span>
                <Button size="sm" variant="outline" on:click={() => (toDisconnect = c)}>Disconnect</Button>
              </div>
            {/each}
          </div>
        {/if}

        {#if showNew}
          <Dialog open={true} title="Connect an assistant" onClose={() => (showNew = false)}>
            <form on:submit={connect} class="space-y-3">
              <div class="space-y-1">
                <label class="text-xs" for="assistant-name">Name</label>
                <Input id="assistant-name" bind:value={newName} required placeholder="Claude Desktop" />
                <p class="text-xs text-muted-foreground">Only shown here so you can recognise this connection later.</p>
              </div>
              <div class="space-y-1">
                <p class="text-xs">Permissions</p>
                <div class="flex flex-wrap gap-3 text-sm">
                  <label class="flex items-center gap-1.5"><input type="checkbox" checked={newScopes.includes("read")} on:change={() => toggleScope("read")} /> read<span class="sr-only"> projects, issues, logs, traces and releases</span></label>
                  <label class="flex items-center gap-1.5"><input type="checkbox" checked={newScopes.includes("write")} on:change={() => toggleScope("write")} /> write<span class="sr-only"> — also change issue status, notes and project settings</span></label>
                </div>
                <p class="text-xs text-muted-foreground">Write includes everything read can do, plus triage actions. Leave it off unless the assistant needs to make changes.</p>
              </div>
              <div class="space-y-1">
                <p class="text-xs">Project access</p>
                <label class="flex items-center gap-1.5 text-sm">
                  <input type="checkbox" bind:checked={restrictProjects} />
                  Restrict to specific projects
                </label>
                {#if restrictProjects}
                  <div class="max-h-32 overflow-y-auto rounded-md border border-border p-2 text-xs">
                    {#each projects as p}
                      <label class="flex items-center gap-1.5">
                        <input type="checkbox" checked={selectedProjectIds.includes(p.id)} on:change={() => toggleProject(p.id)} />
                        {p.name}
                      </label>
                    {/each}
                    {#if projects.length === 0}
                      <p class="text-muted-foreground">No projects yet.</p>
                    {/if}
                  </div>
                  <p class="text-xs text-muted-foreground">Leave unchecked projects inaccessible to this assistant. Select at least one.</p>
                {:else}
                  <p class="text-xs text-muted-foreground">All projects you can access.</p>
                {/if}
              </div>
              <div class="flex gap-2">
                <Button type="submit" size="sm" disabled={busy === "connect" || newScopes.length === 0 || (restrictProjects && selectedProjectIds.length === 0)}>{busy === "connect" ? "Connecting…" : "Connect assistant"}</Button>
                <Button size="sm" variant="outline" on:click={() => (showNew = false)}>Cancel</Button>
              </div>
            </form>
          </Dialog>
        {/if}
      </CardUI.Content>
    </CardUI.Root>

    <p class="text-xs text-muted-foreground">
      An assistant token acts as you and respects your project grants. Revoke it here at any time; disconnecting takes effect immediately.
      Need to change the instance switch? <a href="/settings" class="underline" on:click|preventDefault={() => navigate("/settings")}>Open Settings</a>.
    </p>
  {/if}

  <ConfirmDialog
    open={toDisconnect !== null}
    title={toDisconnect ? `Disconnect ${toDisconnect.name}?` : ""}
    description="The token stops working immediately. The assistant must be approved again to regain access."
    confirmLabel="Disconnect"
    busy={busy === "disconnect"}
    onConfirm={disconnect}
    onCancel={() => { if (busy !== "disconnect") toDisconnect = null; }}
  />
</div>
