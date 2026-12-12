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
  import { now, formatRelative } from "$lib/time";
  import { Bot, Copy, Pencil, TriangleAlert } from "lucide-svelte";

  export let navigate: (to: string) => void;

  let data: MCPConnections | null = null;
  let error = "";
  let busy = "";
  let projects: { id: number; name: string }[] = [];
  let freshToken = "";
  let copied = false;
  let toDisconnect: MCPConnection | null = null;

  // One dialog handles both connecting a new assistant and editing an
  // existing one; `editing` is null for the create flow.
  let showForm = false;
  let editing: MCPConnection | null = null;
  let formName = "";
  let formScopes: string[] = ["read"];
  let formRestrict = false;
  let formProjectIds: number[] = [];
  let formProjectScopes: Record<number, string[]> = {};
  let formSnapshot = "";

  function assistantSnapshot(name: string, scopes: string[], restrict: boolean, projectIds: number[], projectScopes: Record<number, string[]>): string {
    const switches: Record<string, string[]> = {};
    for (const [pid, ps] of Object.entries(projectScopes)) switches[pid] = [...ps].sort();
    return JSON.stringify({ name, scopes: [...scopes].sort(), restrict, projectIds: [...projectIds].sort((a, b) => a - b), projectScopes: switches });
  }

  $: assistantUnchanged = !!editing && assistantSnapshot(formName, formScopes, formRestrict, formProjectIds, formProjectScopes) === formSnapshot;

  async function load() {
    try {
      data = await api.mcpConnections();
      projects = await api.projects();
    } catch (e) {
      error = e instanceof Error ? e.message : "Could not load connected assistants.";
    }
  }

  onMount(load);

  function openCreate() {
    editing = null;
    formName = "";
    formScopes = ["read"];
    formRestrict = false;
    formProjectIds = [];
    formProjectScopes = {};
    formSnapshot = assistantSnapshot(formName, formScopes, formRestrict, formProjectIds, formProjectScopes);
    showForm = true;
  }

  function openEdit(c: MCPConnection) {
    editing = c;
    formName = c.name;
    formScopes = normalizeScopes(c.scopes);
    const ids = c.projectIds ?? (c.projectId != null ? [c.projectId] : []);
    formRestrict = ids.length > 0;
    formProjectIds = [...ids];
    formProjectScopes = {};
    for (const ps of c.projectScopes ?? []) {
      formProjectScopes = { ...formProjectScopes, [ps.projectId]: normalizeScopes(ps.scopes) };
    }
    formSnapshot = assistantSnapshot(formName, formScopes, formRestrict, formProjectIds, formProjectScopes);
    showForm = true;
  }

  // Write implies read on the server; mirror that in the checkboxes so the
  // form never shows a state the assistant cannot actually have.
  function normalizeScopes(scopes: string[]): string[] {
    return scopes.includes("write") && !scopes.includes("read") ? [...scopes, "read"] : [...scopes];
  }

  function toggleScopes(scopes: string[], scope: string): string[] {
    if (scopes.includes(scope)) {
      // Dropping read also drops write, since write includes read.
      return scope === "read" ? scopes.filter((s) => s !== "read" && s !== "write") : scopes.filter((s) => s !== scope);
    }
    return scope === "write" ? [...new Set([...scopes, "write", "read"])] : [...new Set([...scopes, scope])];
  }

  function toggleFormScope(scope: string) {
    formScopes = toggleScopes(formScopes, scope);
  }

  function toggleFormProject(id: number) {
    if (formProjectIds.includes(id)) {
      formProjectIds = formProjectIds.filter((p) => p !== id);
      resetProjectScope(id);
    } else {
      formProjectIds = [...formProjectIds, id];
    }
  }

  function toggleProjectScope(id: number, scope: string) {
    formProjectScopes = { ...formProjectScopes, [id]: toggleScopes(formProjectScopes[id] ?? formScopes, scope) };
  }

  function resetProjectScope(id: number) {
    const next = { ...formProjectScopes };
    delete next[id];
    formProjectScopes = next;
  }

  function sameScopes(a: string[], b: string[]): boolean {
    return a.length === b.length && a.every((s) => b.includes(s));
  }

  function projectName(id: number): string {
    return projects.find((p) => p.id === id)?.name ?? `#${id}`;
  }

  // Effective scopes per project: an explicit override wins, otherwise the
  // assistant inherits the connection's global scopes.
  function projectScopeLabel(c: MCPConnection): string {
    const ids = c.projectIds ?? (c.projectId != null ? [c.projectId] : []);
    if (!ids || ids.length === 0) return "all projects";
    const grants = new Map((c.projectScopes ?? []).map((g) => [g.projectId, g.scopes]));
    return ids.map((id) => `${projectName(id)} (${(grants.get(id) ?? c.scopes).join("+")})`).join(", ");
  }

  async function save(e: Event) {
    e.preventDefault();
    if (!formName.trim() || formScopes.length === 0) return;
    if (formRestrict && formProjectIds.length === 0) return;
    busy = "save";
    try {
      // A project whose scopes match the global ones has no entry: it
      // inherits, so later global changes still apply to it.
      const projectScopes = formRestrict
        ? formProjectIds
            .map((id) => ({ projectId: id, scopes: formProjectScopes[id] ?? formScopes }))
            .filter((g) => g.scopes.length > 0 && !sameScopes(g.scopes, formScopes))
        : [];
      const input = {
        name: formName.trim(),
        scopes: formScopes,
        projectIds: formRestrict ? formProjectIds : null,
        projectScopes,
      };
      if (editing) {
        await api.updateMCPConnection(editing.id, input);
        toast.success(`${input.name} updated. Its token keeps working.`);
      } else {
        const created = await api.createMCPConnection(input);
        freshToken = created.token ?? "";
        toast.success("Assistant connected — copy the token now, it will never be shown again.");
      }
      showForm = false;
      editing = null;
      await load();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save assistant.");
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

</script>

<div class="w-full space-y-4">
  <div>
    <h1 class="text-2xl font-semibold tracking-tight">Connected assistants</h1>
    <p class="text-muted-foreground mt-1 text-sm">AI clients that can talk to this Splat instance on your behalf.</p>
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
        <Button size="sm" class="shrink-0" on:click={openCreate}>Connect assistant</Button>
      </CardUI.Header>
      <CardUI.Content>
        {#if data.connections.length === 0}
          <div class="space-y-2">
            <p class="text-xs text-muted-foreground">No assistants connected yet. Approve one to let it query Splat for you.</p>
            <Button size="sm" variant="outline" on:click={openCreate}>Connect your first assistant</Button>
          </div>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each data.connections as c (c.id)}
              <div class="flex flex-wrap items-center justify-between gap-2 p-2 text-xs">
                <span>
                  <span class="font-medium">{c.name}</span>
                  <span class="block font-mono text-muted-foreground">{c.prefix}… · {c.scopes.join(", ")} · {projectScopeLabel(c)} · created {formatRelative(c.createdAt, $now)} · used {c.lastUsedAt ? formatRelative(c.lastUsedAt, $now) : "never used"}</span>
                </span>
                <span class="flex gap-2">
                  <Button size="sm" variant="outline" on:click={() => openEdit(c)}><Pencil class="size-3" /> Edit</Button>
                  <Button size="sm" variant="outline" on:click={() => (toDisconnect = c)}>Disconnect</Button>
                </span>
              </div>
            {/each}
          </div>
        {/if}

        {#if showForm}
          <Dialog
            open={true}
            title={editing ? `Edit ${editing.name}` : "Connect an assistant"}
            onClose={() => { if (busy !== "save") showForm = false; }}
          >
            <form on:submit={save} class="space-y-3">
              <div class="space-y-1">
                <label class="text-xs" for="assistant-name">Name</label>
                <Input id="assistant-name" bind:value={formName} required placeholder="Claude Desktop" />
                <p class="text-xs text-muted-foreground">Only shown here so you can recognise this connection later.</p>
              </div>
              <div class="space-y-1">
                <p class="text-xs">Default permissions</p>
                <div class="flex flex-wrap gap-3 text-sm">
                  <label class="flex items-center gap-1.5"><input type="checkbox" checked={formScopes.includes("read")} on:change={() => toggleFormScope("read")} /> read<span class="sr-only"> projects, issues, logs, traces and releases</span></label>
                  <label class="flex items-center gap-1.5"><input type="checkbox" checked={formScopes.includes("write")} on:change={() => toggleFormScope("write")} /> write<span class="sr-only"> — also change issue status, notes and project settings</span></label>
                </div>
                <p class="text-xs text-muted-foreground">Write includes read. These apply to tools that are not tied to one project and to every project without its own setting below.</p>
              </div>
              <div class="space-y-1">
                <p class="text-xs">Project access</p>
                <label class="flex items-center gap-1.5 text-sm">
                  <input type="checkbox" bind:checked={formRestrict} />
                  Restrict to specific projects
                </label>
                {#if formRestrict}
                  <div class="max-h-52 overflow-y-auto rounded-md border border-border p-2 text-xs">
                    {#each projects as p}
                      <div class="py-1">
                        <label class="flex items-center gap-1.5">
                          <input type="checkbox" checked={formProjectIds.includes(p.id)} on:change={() => toggleFormProject(p.id)} />
                          {p.name}
                        </label>
                        {#if formProjectIds.includes(p.id)}
                          <div class="ml-5 mt-1 flex flex-wrap items-center gap-3">
                            <label class="flex items-center gap-1"><input type="checkbox" checked={(formProjectScopes[p.id] ?? formScopes).includes("read")} on:change={() => toggleProjectScope(p.id, "read")} /> read</label>
                            <label class="flex items-center gap-1"><input type="checkbox" checked={(formProjectScopes[p.id] ?? formScopes).includes("write")} on:change={() => toggleProjectScope(p.id, "write")} /> write</label>
                            {#if (formProjectScopes[p.id] ?? formScopes).length === 0}
                              <span class="text-destructive">pick read or write</span>
                            {:else if formProjectScopes[p.id]}
                              <button type="button" class="text-muted-foreground underline" on:click={() => resetProjectScope(p.id)}>use default</button>
                            {:else}
                              <span class="text-muted-foreground">inherits default</span>
                            {/if}
                          </div>
                        {/if}
                      </div>
                    {/each}
                    {#if projects.length === 0}
                      <p class="text-muted-foreground">No projects yet.</p>
                    {/if}
                  </div>
                  <p class="text-xs text-muted-foreground">Unchecked projects stay inaccessible. Each checked project can have its own read/write setting, e.g. read on one and write on another.</p>
                {:else}
                  <p class="text-xs text-muted-foreground">All projects you can access, with the default permissions above.</p>
                {/if}
              </div>
              <div class="flex gap-2">
                <Button
                  type="submit"
                  size="sm"
                  disabled={busy === "save" || !formName.trim() || assistantUnchanged || formScopes.length === 0 || (formRestrict && (formProjectIds.length === 0 || formProjectIds.some((id) => (formProjectScopes[id] ?? formScopes).length === 0)))}
                >
                  {busy === "save" ? "Saving…" : editing ? "Save changes" : "Connect assistant"}
                </Button>
                <Button size="sm" variant="outline" on:click={() => (showForm = false)}>Cancel</Button>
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
