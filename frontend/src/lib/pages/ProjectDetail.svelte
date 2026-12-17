<script lang="ts">
  import { onMount } from "svelte";
  import { api, type ProjectDetail, type SourceMapMeta, type ProjectAccess, type User, type RepoConfig, type ForwardingConfig, type ProjectQuota, type AlertRule, type AlertRuleInput, type Integration, type RoutingOverride } from "$lib/api";
  import * as CardUI from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import { toast } from "svelte-sonner";
  import { copyText } from "$lib/clipboard";
  import Badge from "$lib/components/badge.svelte";
  import Breadcrumb from "$lib/components/Breadcrumb.svelte";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import Dialog from "$lib/components/Dialog.svelte";
  import PlatformIcon from "$lib/components/PlatformIcon.svelte";
  import ProjectLogo from "$lib/components/ProjectLogo.svelte";
  import { loadPersisted, savePersisted, isStringIn } from "$lib/persisted";
  import { queryParam, replaceQuery } from "$lib/urlquery";
  import ProjectOverview from "$lib/pages/ProjectOverview.svelte";
  import ProjectLogs from "$lib/pages/ProjectLogs.svelte";
  import ProjectTraces from "$lib/pages/ProjectTraces.svelte";
  import ProjectPerformance from "$lib/pages/ProjectPerformance.svelte";
  import ProjectCrons from "$lib/pages/ProjectCrons.svelte";
  import ProjectMetrics from "$lib/pages/ProjectMetrics.svelte";
  import { Copy, RefreshCw, Trash2, Upload, Check, Rocket, FlaskConical, LayoutDashboard, Terminal, SlidersHorizontal, Users, ScrollText, Activity, GitBranch, TriangleAlert, Bell, Timer, Gauge, ChartLine } from "lucide-svelte";

  export let id: string;
  export let navigate: (path: string) => void;
  export let initialTab: string = "";

  const MAX_LOGO_BYTES = 512 * 1024;
  const LOGO_ACCEPT = "image/png,image/jpeg,image/gif,image/webp,image/svg+xml";

  let data: ProjectDetail | null = null;
  let error = "";
  let maps: SourceMapMeta[] = [];
  let mapRelease = "";
  let mapBundleUrl = "";
  let mapBusy = false;
  let rotated = false;
  let rotatedTimer: ReturnType<typeof setTimeout>;
  let confirmDeleteProject = false;
  let confirmDeleteMap: number | null = null;
  let confirmRotate = false;
  let rotateBusy = false;
  let deleteBusy = false;
  let testBusy = false;
  let isAdmin = false;
  let access: ProjectAccess | null = null;
  let accessUsers: User[] = [];
  let grantUserId: number | null = null;
  let showGrant = false;
  let confirmRevoke: { id: number; username: string } | null = null;
  let repo: RepoConfig | null = null;
  let forwarding: ForwardingConfig | null = null;
  let forwardingDsn = "";
  let forwardingBusy = false;
  let quota: ProjectQuota | null = null;
  let quotaForm = { hourly: "" as string, daily: "" as string, inheritHourly: true, inheritDaily: true };
  let alertRules: AlertRule[] = [];
  let allIntegrations: Integration[] = [];
  let editingAlertRule: (AlertRuleInput & { id?: number }) | null = null;
  let confirmDeleteAlertRule: number | null = null;
  let quotaBusy = false;
  let repoForm = { provider: "github", baseUrl: "", owner: "", repo: "", branch: "main", token: "", labels: "", titlePrefix: "", footer: "" };
  let repoBusy = false;
  let confirmUnlinkRepo = false;
  // Save buttons stay disabled until the form differs from the last loaded
  // or saved state; each save refreshes its baseline on success.
  let projectBusy = false;
  let savedProjectSnapshot = "";
  let savedQuotaSnapshot = "";
  let savedRepoSnapshot = JSON.stringify(repoForm);
  let alertRuleBusy = false;
  let alertRuleSnapshot = "";

  const ptabs = [
    { id: "overview", label: "Overview", icon: LayoutDashboard },
    { id: "setup", label: "Setup", icon: Terminal },
    { id: "settings", label: "Settings", icon: SlidersHorizontal },
    { id: "alerts", label: "Alerts", icon: Bell },
    { id: "sourcemaps", label: "Source maps", icon: Upload },
    { id: "logs", label: "Logs", icon: ScrollText },
    { id: "traces", label: "Traces", icon: Activity },
    { id: "performance", label: "Performance", icon: Gauge },
    { id: "metrics", label: "Metrics", icon: ChartLine },
    { id: "crons", label: "Crons", icon: Timer },
    { id: "repository", label: "Repository", icon: GitBranch },
    { id: "access", label: "Access", icon: Users, adminOnly: true },
  ];
  const autoResolveOptions = [
    { seconds: 0, label: "Off" },
    { seconds: 3600, label: "After 1 hour" },
    { seconds: 6 * 3600, label: "After 6 hours" },
    { seconds: 24 * 3600, label: "After 1 day" },
    { seconds: 3 * 24 * 3600, label: "After 3 days" },
    { seconds: 7 * 24 * 3600, label: "After 7 days" },
    { seconds: 14 * 24 * 3600, label: "After 14 days" },
    { seconds: 30 * 24 * 3600, label: "After 30 days" },
  ];
  const ptabIds = ptabs.map((t) => t.id);
  const urlTab = queryParam(window.location.search, "tab");
  // Deep routes (/projects/6/logs) win over ?tab=, which wins over the
  // persisted tab — every project view stays linkable either way.
  const forcedTab = [initialTab, urlTab].find((t) => t && ptabIds.includes(t));
  const ptabKey = `splat.project.${id}.tab`;
  let ptab = forcedTab ?? loadPersisted<string>(ptabKey, "overview", isStringIn(ptabIds));
  $: savePersisted(ptabKey, ptab);
  $: replaceQuery({ tab: ptab === "overview" ? null : ptab });
  $: visiblePtabs = ptabs.filter((t) => !t.adminOnly || isAdmin);
  $: if (!visiblePtabs.some((t) => t.id === ptab)) ptab = "overview";
  $: projectDirty = !!data && !!savedProjectSnapshot && projectSnapshot(data.project) !== savedProjectSnapshot;
  $: projectValid = !!data && Number.isInteger(data.project.retentionDays) && data.project.retentionDays >= 0;
  $: quotaDirty = !!quota && JSON.stringify(quotaForm) !== savedQuotaSnapshot;
  $: quotaValid = quotaLimitValid(quotaForm.inheritHourly, quotaForm.hourly) && quotaLimitValid(quotaForm.inheritDaily, quotaForm.daily);
  $: repoDirty = JSON.stringify(repoForm) !== savedRepoSnapshot;
  $: alertRuleDirty = !!editingAlertRule && JSON.stringify(editingAlertRule) !== alertRuleSnapshot;

  function projectSnapshot(p: ProjectDetail["project"]): string {
    return JSON.stringify({ name: p.name, defaultEnvironment: p.defaultEnvironment, platform: p.platform, retentionDays: p.retentionDays, autoResolveAfterSeconds: p.autoResolveAfterSeconds, enabled: p.enabled, logo: p.logo });
  }

  function quotaFormFrom(q: ProjectQuota) {
    return {
      hourly: q.hourlyOverride == null ? "" : String(q.hourlyOverride),
      daily: q.dailyOverride == null ? "" : String(q.dailyOverride),
      inheritHourly: q.hourlyOverride == null,
      inheritDaily: q.dailyOverride == null,
    };
  }

  function quotaLimitValid(inherit: boolean, raw: string): boolean {
    if (inherit) return true;
    const n = raw.trim() === "" ? 0 : Number(raw);
    return Number.isInteger(n) && n >= 0;
  }

  async function loadAccess() {
    try {
      const me = await api.me();
      isAdmin = me.role === "admin";
      try {
        forwarding = await api.projectForwarding(id);
      } catch {
        forwarding = null;
      }
      repo = await api.projectRepo(id);
      if (repo) {
        repoForm = {
          provider: repo.provider, baseUrl: repo.baseUrl, owner: repo.owner, repo: repo.repo, branch: repo.branch ?? "main", token: "",
          labels: (repo.labels ?? []).join(", "), titlePrefix: repo.titlePrefix ?? "", footer: repo.footer ?? "",
        };
        savedRepoSnapshot = JSON.stringify(repoForm);
      }
      if (isAdmin) {
        const [a, u] = await Promise.all([api.projectAccess(id), api.users()]);
        access = a;
        accessUsers = u;
      }
      try {
        quota = await api.projectQuota(id);
        quotaForm = quotaFormFrom(quota);
        savedQuotaSnapshot = JSON.stringify(quotaForm);
      } catch {
        // Quota reporting unavailable; the card stays hidden.
      }
    } catch {
      // Non-admins get 401 here; the card simply stays hidden.
    }
  }

  async function saveRepo(e: Event) {
    e.preventDefault();
    if (repoBusy || !repoDirty) return;
    repoBusy = true;
    try {
      repo = await api.saveProjectRepo(id, {
        provider: repoForm.provider, baseUrl: repoForm.baseUrl, owner: repoForm.owner,
        repo: repoForm.repo, branch: repoForm.branch, token: repoForm.token,
        labels: repoForm.labels.split(/[\n,]/).map((s) => s.trim()).filter(Boolean),
        titlePrefix: repoForm.titlePrefix, footer: repoForm.footer,
      });
      repoForm = { ...repoForm, token: "" };
      savedRepoSnapshot = JSON.stringify(repoForm);
      toast.success("Repository linked.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save repository.");
    } finally {
      repoBusy = false;
    }
  }

  async function saveForwarding(e: Event) {
    e.preventDefault();
    if (!forwardingDsn.trim()) {
      toast.error("Enter a target DSN first.");
      return;
    }
    forwardingBusy = true;
    try {
      forwarding = await api.saveProjectForwarding(id, { dsn: forwardingDsn.trim() });
      forwardingDsn = "";
      toast.success("Event forwarding updated.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save forwarding.");
    } finally {
      forwardingBusy = false;
    }
  }

  async function clearForwarding() {
    forwardingBusy = true;
    try {
      await api.deleteProjectForwarding(id);
      forwarding = { hasDsn: false, endpoint: "" };
      forwardingDsn = "";
      toast.success("Event forwarding disabled.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not disable forwarding.");
    } finally {
      forwardingBusy = false;
    }
  }

  async function testRepo() {
    repoBusy = true;
    try {
      const r = await api.testProjectRepo(id);
      if (r.ok) toast.success(r.message);
      else toast.error(r.message);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Connection test failed.");
    } finally {
      repoBusy = false;
    }
  }

  async function unlinkRepo() {
    try {
      await api.deleteProjectRepo(id);
      repo = null;
      repoForm = { provider: "github", baseUrl: "", owner: "", repo: "", branch: "main", token: "", labels: "", titlePrefix: "", footer: "" };
      savedRepoSnapshot = JSON.stringify(repoForm);
      toast.success("Repository unlinked — existing issue links are kept.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not unlink repository.");
    } finally {
      confirmUnlinkRepo = false;
    }
  }

  async function grantAccess() {
    if (!grantUserId) return;
    try {
      await api.grantProjectMember(id, grantUserId);
      grantUserId = null;
      showGrant = false;
      access = await api.projectAccess(id);
      toast.success("Access granted.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not grant access.");
    }
  }

  async function revokeAccess() {
    if (!confirmRevoke) return;
    try {
      await api.revokeProjectMember(id, confirmRevoke.id);
      access = await api.projectAccess(id);
      toast.success("Access revoked.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not revoke access.");
    } finally {
      confirmRevoke = null;
    }
  }

  function accessUsername(uid: number): string {
    return accessUsers.find((u) => u.id === uid)?.username ?? `User ${uid}`;
  }

  async function sendTestEvent() {
    testBusy = true;
    try {
      const r = await api.testEvent(id);
      toast.success("Test event ingested — opening its issue.");
      navigate(`/issues/${r.issueId}`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Test event failed.");
    } finally {
      testBusy = false;
    }
  }

  async function loadAlerts() {
    try {
      const [r, ints] = await Promise.all([api.rules(Number(id)), api.integrations()]);
      alertRules = r;
      allIntegrations = ints;
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not load alert rules.");
    }
  }

  function newAlertRule() {
    editingAlertRule = { name: "", projectId: Number(id), environment: "", notifyNewIssue: true, notifyThreshold: 0, notifyReopened: true, notifyNewEvent: false, cooldownSeconds: 300, integrations: [] };
    alertRuleSnapshot = JSON.stringify(editingAlertRule);
  }

  function editAlertRule(r: AlertRule) {
    editingAlertRule = { id: r.id, name: r.name, projectId: Number(id), environment: r.environment, notifyNewIssue: r.notifyNewIssue, notifyThreshold: r.notifyThreshold, notifyReopened: r.notifyReopened, notifyNewEvent: r.notifyNewEvent, cooldownSeconds: r.cooldownSeconds, integrations: (r.integrations ?? []).map((l) => ({ integrationId: l.integrationId, routingOverride: { ...(l.routingOverride ?? {}) } })) };
    alertRuleSnapshot = JSON.stringify(editingAlertRule);
  }

  async function saveAlertRule(e: Event) {
    e.preventDefault();
    if (!editingAlertRule || alertRuleBusy || !alertRuleDirty) return;
    alertRuleBusy = true;
    try {
      const { id: rid, ...input } = editingAlertRule;
      if (rid) await api.updateRule(rid, input);
      else await api.createRule(input);
      editingAlertRule = null;
      await loadAlerts();
      toast.success("Alert rule saved.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save alert rule.");
    } finally {
      alertRuleBusy = false;
    }
  }

  async function deleteAlertRule() {
    if (confirmDeleteAlertRule === null) return;
    try {
      await api.deleteRule(confirmDeleteAlertRule);
      await loadAlerts();
      toast.success("Alert rule deleted.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Delete failed.");
    } finally {
      confirmDeleteAlertRule = null;
    }
  }

  function toggleAlertIntegration(integrationId: number) {
    if (!editingAlertRule) return;
    const list = editingAlertRule.integrations ?? [];
    if (list.some((l) => l.integrationId === integrationId)) {
      editingAlertRule.integrations = list.filter((l) => l.integrationId !== integrationId);
    } else {
      editingAlertRule.integrations = [...list, { integrationId, routingOverride: {} }];
    }
  }

  function alertOverride(integrationId: number): RoutingOverride {
    const l = (editingAlertRule?.integrations ?? []).find((x) => x.integrationId === integrationId);
    if (!l) return {};
    if (!l.routingOverride) l.routingOverride = {};
    return l.routingOverride;
  }

  async function load() {
    try {
      data = await api.project(id);
      savedProjectSnapshot = projectSnapshot(data.project);
      maps = await api.sourceMaps(id);
      await loadAccess();
      await loadAlerts();
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load project.";
    }
  }

  async function uploadMap(e: Event) {
    e.preventDefault();
    const input = document.getElementById("sourcemap-file") as HTMLInputElement | null;
    const file = input?.files?.[0];
    if (!file) {
      toast.success("Choose a .map file first.");
      return;
    }
    if (!mapBundleUrl.trim()) {
      toast.success("Bundle URL is required (e.g. https://example.com/static/app.min.js).");
      return;
    }
    mapBusy = true;
    try {
      const content = await file.text();
      await api.uploadSourceMap(id, { release: mapRelease.trim(), bundleUrl: mapBundleUrl.trim(), content });
      maps = await api.sourceMaps(id);
      toast.success(`Source map uploaded for ${mapBundleUrl.trim()}.`);
      mapRelease = "";
      mapBundleUrl = "";
      if (input) input.value = "";
    } catch (err) {
      toast.error(`Upload failed: ${err instanceof Error ? err.message : err}`);
    } finally {
      mapBusy = false;
    }
  }

  async function deleteMap() {
    if (confirmDeleteMap === null) return;
    deleteBusy = true;
    try {
      await api.deleteSourceMap(id, confirmDeleteMap);
      maps = await api.sourceMaps(id);
      toast.success("Source map deleted.");
    } catch (e) {
      toast.error(`Delete failed: ${e instanceof Error ? e.message : e}`);
    } finally {
      deleteBusy = false;
      confirmDeleteMap = null;
    }
  }

  function setLogo(value: string) {
    if (!data) return;
    data = { ...data, project: { ...data.project, logo: value } };
  }

  function readLogo(file: File): Promise<string> {
    return new Promise((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => (typeof reader.result === "string" ? resolve(reader.result) : reject(new Error("Could not read that image.")));
      reader.onerror = () => reject(new Error("Could not read that image."));
      reader.readAsDataURL(file);
    });
  }

  async function pickLogo(e: Event) {
    const input = e.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    try {
      if (!file.type.startsWith("image/")) throw new Error("Choose an image file.");
      if (file.size > MAX_LOGO_BYTES) throw new Error(`Logo must be at most ${MAX_LOGO_BYTES / 1024} KiB.`);
      setLogo(await readLogo(file));
      toast.success("Logo selected — press Save to apply it.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err));
    } finally {
      input.value = "";
    }
  }

  function removeLogo() {
    setLogo("");
    toast.success("Logo removed — press Save to apply.");
  }

  async function save(e: Event) {
    e.preventDefault();
    if (!data || projectBusy || !projectDirty || !projectValid) return;
    projectBusy = true;
    try {
      const updated = await api.updateProject(id, {
        name: data.project.name,
        defaultEnvironment: data.project.defaultEnvironment,
        platform: data.project.platform,
        retentionDays: data.project.retentionDays,
        autoResolveAfterSeconds: data.project.autoResolveAfterSeconds,
        enabled: data.project.enabled,
        logo: data.project.logo,
      });
      data = updated;
      savedProjectSnapshot = projectSnapshot(data.project);
      toast.success("Saved.");
    } catch (err) {
      toast.error(`Save failed: ${err instanceof Error ? err.message : err}`);
    } finally {
      projectBusy = false;
    }
  }

  function quotaLimitText(q: ProjectQuota, window: "hour" | "day"): string {
    const limit = window === "hour" ? q.hourly : q.daily;
    const used = window === "hour" ? q.usedHour : q.usedDay;
    if (limit <= 0) return `${used} events (unlimited)`;
    return `${used} / ${limit} events`;
  }

  async function saveQuota(e: Event) {
    e.preventDefault();
    if (quotaBusy || !quotaDirty || !quotaValid) return;
    quotaBusy = true;
    try {
      const parse = (inherit: boolean, raw: string): number | null => {
        if (inherit) return null;
        const n = raw.trim() === "" ? 0 : Number(raw);
        if (!Number.isInteger(n) || n < 0) throw new Error("Limits must be whole numbers >= 0 (0 = unlimited).");
        return n;
      };
      quota = await api.saveProjectQuota(id, {
        hourly: parse(quotaForm.inheritHourly, quotaForm.hourly),
        daily: parse(quotaForm.inheritDaily, quotaForm.daily),
      });
      quotaForm = quotaFormFrom(quota);
      savedQuotaSnapshot = JSON.stringify(quotaForm);
      toast.success("Quota updated.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save quota.");
    } finally {
      quotaBusy = false;
    }
  }

  async function rotate() {
    rotateBusy = true;
    try {
      const r = await api.rotateProjectKey(id);
      if (data) data = { ...data, dsn: r.dsn };
      rotated = true;
      clearTimeout(rotatedTimer);
      rotatedTimer = setTimeout(() => (rotated = false), 4000);
      toast.success("DSN rotated — update your apps to the new DSN.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Rotate failed.");
    } finally {
      rotateBusy = false;
      confirmRotate = false;
    }
  }

  async function remove() {
    deleteBusy = true;
    try {
      await api.deleteProject(id);
      navigate("/projects");
    } catch (e) {
      toast.error(`Delete failed: ${e instanceof Error ? e.message : e}`);
    } finally {
      deleteBusy = false;
      confirmDeleteProject = false;
    }
  }

  async function copy(text: string) {
    if (await copyText(text)) {
      toast.success("Copied to clipboard.");
    } else {
      toast.error("Copy failed — select the text to copy manually.");
    }
  }

  function viewIssues() {
    navigate(`/issues?project=${encodeURIComponent(id)}`);
  }

  onMount(load);
</script>

{#if error}
  <Alert.Root variant="destructive">
    <TriangleAlert />
    <Alert.Title>Couldn't load the project</Alert.Title>
    <Alert.Description>{error}</Alert.Description>
  </Alert.Root>
{:else if !data}
  <div class="w-full space-y-4" role="status" aria-label="Loading project">
    <Skeleton class="h-8 w-1/3" />
    <Skeleton class="h-24 w-full" />
    <Skeleton class="h-64 w-full" />
  </div>
{:else}
  <div class="w-full space-y-4">
    <Breadcrumb
      {navigate}
      items={[{ label: "Projects", href: "/projects" }, { label: data.project.name }]}
    />
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex min-w-0 items-center gap-3">
        <ProjectLogo logo={data.project.logo} platform={data.project.platform} size={32} />
        <div class="min-w-0">
          <h1 class="truncate text-2xl font-semibold tracking-tight">{data.project.name}</h1>
          <div class="mt-1 flex flex-wrap items-center gap-2">
            <Badge>{data.platformLabel}</Badge>
            <span class="font-mono text-xs text-muted-foreground">{data.project.slug} · {data.project.defaultEnvironment}</span>
            {#if !data.project.enabled}<Badge variant="secondary">disabled</Badge>{/if}
          </div>
        </div>
      </div>
      <Button size="sm" variant="outline" on:click={() => navigate(`/projects/${id}/releases`)}><Rocket class="h-4 w-4" /> Releases</Button>
      <Button size="sm" variant="outline" on:click={viewIssues}><TriangleAlert class="h-4 w-4" /> Issues</Button>
      <Button size="sm" variant="outline" disabled={testBusy} on:click={sendTestEvent}><FlaskConical class="h-4 w-4" /> {testBusy ? "Sending…" : "Send test event"}</Button>
      <Button size="sm" variant="destructive" on:click={() => (confirmDeleteProject = true)}><Trash2 class="h-4 w-4" /> Delete</Button>
    </div>

    <ConfirmDialog
      open={confirmDeleteProject}
      title="Delete project?"
      description={`“${data.project.name}” and all its issues, events and source maps will be permanently deleted. This cannot be undone.`}
      confirmLabel="Delete project"
      busy={deleteBusy}
      onConfirm={remove}
      onCancel={() => { if (!deleteBusy) confirmDeleteProject = false; }}
    />

    <ConfirmDialog
      open={confirmDeleteMap !== null}
      title="Delete source map?"
      description="New events will show minified frames again."
      confirmLabel="Delete"
      busy={deleteBusy}
      onConfirm={deleteMap}
      onCancel={() => { if (!deleteBusy) confirmDeleteMap = null; }}
    />

    <ConfirmDialog
      open={confirmRotate}
      title="Rotate DSN key?"
      description="The current DSN stops working immediately. Update every app using it, or their events will be rejected."
      confirmLabel="Rotate key"
      busy={rotateBusy}
      onConfirm={rotate}
      onCancel={() => { if (!rotateBusy) confirmRotate = false; }}
    />

    <div class="flex flex-col gap-4 md:flex-row">
      <nav aria-label="Project sections" class="flex shrink-0 gap-1 overflow-x-auto md:w-48 md:flex-col">
        {#each visiblePtabs as t}
          <button
            class={"flex items-center gap-2 whitespace-nowrap rounded-md px-3 py-2 text-sm font-medium transition-colors " + (ptab === t.id ? "bg-primary text-primary-foreground" : "text-muted-foreground hover:bg-muted hover:text-foreground")}
            aria-current={ptab === t.id ? "location" : undefined}
            on:click={() => (ptab = t.id)}
          >
            <svelte:component this={t.icon} class="h-4 w-4" />
            {t.label}
          </button>
        {/each}
      </nav>
      <div class="min-w-0 flex-1 space-y-4">
        {#if ptab === "overview"}
    <CardUI.Root class="gap-0">
      <CardUI.Header class="flex-row items-center justify-between">
        <CardUI.Title>
          DSN
          {#if rotated}<span class="ml-2 inline-flex items-center gap-1 rounded-full bg-green-100 px-2 py-0.5 text-xs font-semibold text-green-700 dark:bg-green-900 dark:text-green-300"><Check class="h-3 w-3" /> Rotated</span>{/if}
        </CardUI.Title>
        <span class="flex gap-2">
          <Button size="sm" variant="outline" aria-label="Copy DSN" on:click={() => data && copy(data.dsn)}><Copy class="h-4 w-4" /></Button>
          <Button size="sm" variant="outline" on:click={() => (confirmRotate = true)}><RefreshCw class="h-4 w-4" /> Rotate</Button>
        </span>
      </CardUI.Header>
      <CardUI.Content>
        <code class="block overflow-x-auto rounded-md bg-muted p-2 font-mono text-xs transition-colors {rotated ? 'ring-2 ring-green-500' : ''}">{data.dsn}</code>
        <p class="mt-2 text-xs text-muted-foreground tabular-nums">{data.stats.events7d} events / 7d · {data.stats.unresolved} unresolved</p>
      </CardUI.Content>
    </CardUI.Root>

    <ProjectOverview projectId={id} {navigate} />
        {:else if ptab === "setup"}
    <CardUI.Root class="gap-0">
      <CardUI.Header class="flex-row items-start justify-between gap-2">
        <div>
          <CardUI.Title>Setup — {data.platformLabel}</CardUI.Title>
          <CardUI.Description>{data.platformInstall}</CardUI.Description>
        </div>
        <Button size="sm" variant="outline" class="shrink-0" aria-label="Copy setup snippet" on:click={() => data && copy(data.platformSnippet)}><Copy class="h-4 w-4" /> Copy</Button>
      </CardUI.Header>
      <CardUI.Content>
        <pre class="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs">{data.platformSnippet}</pre>
      </CardUI.Content>
    </CardUI.Root>
    <CardUI.Root class="gap-0">
      <CardUI.Header>
        <CardUI.Title>Forward incoming events</CardUI.Title>
        <CardUI.Description>Optionally mirror accepted envelopes and events to another endpoint. Forwarding is best-effort and asynchronous: a slow or unreachable target never delays ingestion, and failures are only logged. The DSN is encrypted at rest and is never displayed again.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
        {#if forwarding?.hasDsn}
          <p class="text-sm">Forwarding to <code class="font-mono">{forwarding.endpoint}</code></p>
        {:else}
          <p class="text-sm text-muted-foreground">Forwarding is off.</p>
        {/if}
        {#if isAdmin}
          <form on:submit={saveForwarding} class="mt-3 flex flex-wrap items-end gap-2">
            <div class="min-w-0 flex-1 space-y-1">
              <label class="text-xs" for="forward-dsn">Target DSN {forwarding?.hasDsn ? "(replaces the current one)" : ""}</label>
              <Input id="forward-dsn" type="password" bind:value={forwardingDsn} placeholder="https://key@host/42" autocomplete="off" />
              <p class="text-xs text-muted-foreground">Local and private hosts are refused unless the instance opts in with SPLAT_ALLOW_PRIVATE_FORWARDING.</p>
            </div>
            <Button type="submit" size="sm" disabled={forwardingBusy || !forwardingDsn.trim()}>Save</Button>
            {#if forwarding?.hasDsn}
              <Button type="button" size="sm" variant="outline" disabled={forwardingBusy} on:click={clearForwarding}>Disable</Button>
            {/if}
          </form>
        {/if}
      </CardUI.Content>
    </CardUI.Root>
        {:else if ptab === "settings"}
    <CardUI.Root class="gap-0">
      <CardUI.Header>
        <CardUI.Title>Settings</CardUI.Title>
      </CardUI.Header>
      <CardUI.Content>
      <form on:submit={save} class="space-y-3">
        <div class="flex flex-wrap items-start gap-3">
          <div class="flex h-12 w-12 shrink-0 items-center justify-center overflow-hidden rounded-md border bg-muted">
            <ProjectLogo logo={data.project.logo} platform={data.project.platform} size={40} />
          </div>
          <div class="min-w-0 flex-1 space-y-1">
            <label class="text-xs" for="project-logo">Logo</label>
            <input id="project-logo" type="file" accept={LOGO_ACCEPT} class="block w-full text-xs" on:change={pickLogo} />
            <p class="text-xs text-muted-foreground">PNG, JPEG, GIF, WebP or SVG, up to {MAX_LOGO_BYTES / 1024} KiB. Stored with the project; press Save to apply.</p>
          </div>
          {#if data.project.logo}
            <Button type="button" size="sm" variant="outline" on:click={removeLogo}>Remove logo</Button>
          {/if}
        </div>
        <div class="grid grid-cols-2 gap-3">
          <div class="space-y-1"><label class="text-xs" for="name-1">Name</label><Input id="name-1" bind:value={data.project.name} /></div>
          <div class="space-y-1"><label class="text-xs" for="default-environment-2">Default environment</label><Input id="default-environment-2" bind:value={data.project.defaultEnvironment} /></div>
          <div class="space-y-1"><label class="text-xs" for="retention-days-0-keep-foreve-3">Retention (days, 0 = keep forever)</label><Input id="retention-days-0-keep-foreve-3" type="number" min="0" bind:value={data.project.retentionDays} /></div>
          <div class="space-y-1">
            <label class="text-xs" for="project-platform">Platform</label>
            <select id="project-platform" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={data.project.platform}>
              {#each data.platforms as p}<option value={p.id}>{p.label}</option>{/each}
            </select>
          </div>
          <div class="space-y-1">
            <label class="text-xs" for="project-auto-resolve">Auto-resolve quiet issues</label>
            <select id="project-auto-resolve" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={data.project.autoResolveAfterSeconds}>
              {#each autoResolveOptions as opt}<option value={opt.seconds}>{opt.label}</option>{/each}
            </select>
            <p class="text-xs text-muted-foreground">Resolve issues after this long with no new events. Reopening one by hand leaves it alone for the same window.</p>
          </div>
        </div>
        <label class="flex items-center gap-2 text-sm"><input type="checkbox" bind:checked={data.project.enabled} /> Enabled</label>
        <Button type="submit" size="sm" disabled={projectBusy || !projectDirty || !projectValid}>{projectBusy ? "Saving…" : "Save"}</Button>
      </form>
      </CardUI.Content>
    </CardUI.Root>
    {#if quota}
    <CardUI.Root class="gap-0">
      <CardUI.Header>
        <CardUI.Title>Ingestion quota</CardUI.Title>
        <CardUI.Description>Spike protection over stored error events. Over-quota ingestion is rejected with 429 until usage drops; the operator is alerted through the normal channels.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3 text-sm">
        <p>Last hour: <span class="font-mono">{quotaLimitText(quota, "hour")}</span>
          {#if quota.breachedHour}<span class="ml-1 rounded-md bg-red-600/15 px-1.5 py-0.5 text-[11px] font-medium text-red-600 dark:text-red-400">over quota</span>{/if}</p>
        <p>Last day: <span class="font-mono">{quotaLimitText(quota, "day")}</span>
          {#if quota.breachedDay}<span class="ml-1 rounded-md bg-red-600/15 px-1.5 py-0.5 text-[11px] font-medium text-red-600 dark:text-red-400">over quota</span>{/if}</p>
        {#if isAdmin}
          <form on:submit={saveQuota} class="space-y-3 border-t border-border pt-3">
            <div class="grid grid-cols-2 gap-3">
              <div class="space-y-1">
                <label class="text-xs" for="hourly-limit-0-unlimited-4">Hourly limit (0 = unlimited)</label>
                <Input id="hourly-limit-0-unlimited-4" type="number" min="0" bind:value={quotaForm.hourly} disabled={quotaForm.inheritHourly} placeholder="inherit" />
                <label class="flex items-center gap-1 text-xs text-muted-foreground"><input type="checkbox" bind:checked={quotaForm.inheritHourly} /> Inherit instance default</label>
              </div>
              <div class="space-y-1">
                <label class="text-xs" for="daily-limit-0-unlimited-5">Daily limit (0 = unlimited)</label>
                <Input id="daily-limit-0-unlimited-5" type="number" min="0" bind:value={quotaForm.daily} disabled={quotaForm.inheritDaily} placeholder="inherit" />
                <label class="flex items-center gap-1 text-xs text-muted-foreground"><input type="checkbox" bind:checked={quotaForm.inheritDaily} /> Inherit instance default</label>
              </div>
            </div>
            <Button type="submit" size="sm" disabled={quotaBusy || !quotaDirty || !quotaValid}>{quotaBusy ? "Saving…" : "Save quota"}</Button>
          </form>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
    {/if}
        {:else if ptab === "alerts"}
    <CardUI.Root class="gap-0">
      <CardUI.Header class="flex-row items-start justify-between gap-2">
        <div>
          <CardUI.Title>Alerts</CardUI.Title>
          <CardUI.Description>Rules for this project. Link integrations created under Settings → Notifications; overrides route e.g. to a different chat per project.</CardUI.Description>
        </div>
        <Button size="sm" variant="outline" class="shrink-0" on:click={newAlertRule}>New rule</Button>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        {#if alertRules.length === 0}
          <p class="text-xs text-muted-foreground">No rules for this project yet — nothing will alert. New projects get a default silent rule; link an integration to activate it.</p>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each alertRules as r}
              <div class="flex flex-wrap items-center justify-between gap-2 p-2 text-xs">
                <span>
                  <span class="font-medium">{r.name || "(unnamed rule)"}</span>
                  <span class="text-muted-foreground">{r.environment ? ` · ${r.environment}` : ""} · cooldown {r.cooldownSeconds}s</span>
                  <span class="block text-muted-foreground">→ {(r.integrations?.length ? r.integrations.map((l) => l.integrationName || `integration ${l.integrationId}`) : ["no destinations"]).join(", ")}</span>
                </span>
                <span class="flex gap-2">
                  <Button size="sm" variant="outline" on:click={() => editAlertRule(r)}>Edit</Button>
                  <Button size="sm" variant="outline" on:click={() => (confirmDeleteAlertRule = r.id)}>Delete</Button>
                </span>
              </div>
            {/each}
          </div>
        {/if}
        {#if allIntegrations.length === 0}
          <p class="text-xs text-muted-foreground">No integrations yet — create one under Settings → Notifications first.</p>
        {/if}
        {#if editingAlertRule}
          <Dialog open={true} title={editingAlertRule.id ? "Edit alert rule" : "New alert rule"} onClose={() => (editingAlertRule = null)}>
            <form on:submit={saveAlertRule} class="space-y-3">
              <div class="grid grid-cols-2 gap-3">
                <div class="space-y-1"><label class="text-xs" for="name-6">Name</label><Input id="name-6" bind:value={editingAlertRule.name} placeholder="Production alerts" /></div>
                <div class="space-y-1"><label class="text-xs" for="environment-blank-all-7">Environment (blank = all)</label><Input id="environment-blank-all-7" bind:value={editingAlertRule.environment} placeholder="production" /></div>
                <div class="space-y-1"><label class="text-xs" for="cooldown-seconds-8">Cooldown (seconds)</label><Input id="cooldown-seconds-8" type="number" bind:value={editingAlertRule.cooldownSeconds} /></div>
                <div class="space-y-1"><label class="text-xs" for="alert-at-event-count-0-off-9">Alert at event count (0 = off)</label><Input id="alert-at-event-count-0-off-9" type="number" bind:value={editingAlertRule.notifyThreshold} /></div>
              </div>
              <div class="flex gap-4 text-sm">
                <label class="flex items-center gap-2"><input type="checkbox" bind:checked={editingAlertRule.notifyNewIssue} /> New issues</label>
                <label class="flex items-center gap-2"><input type="checkbox" bind:checked={editingAlertRule.notifyReopened} /> Reopened</label>
                <label class="flex items-center gap-2"><input type="checkbox" bind:checked={editingAlertRule.notifyNewEvent} /> Every new event</label>
              </div>
              <div class="space-y-2">
                <p class="text-xs">Integrations</p>
                {#each allIntegrations as i}
                  <label class="flex items-center gap-2 text-sm">
                    <input type="checkbox" checked={(editingAlertRule.integrations ?? []).some((l) => l.integrationId === i.id)} on:change={() => toggleAlertIntegration(i.id)} />
                    <span class="font-medium">{i.name}</span><span class="text-muted-foreground">· {i.provider}</span>
                  </label>
                {/each}
              </div>
              <div class="flex gap-2">
                <Button type="submit" size="sm" disabled={alertRuleBusy || !alertRuleDirty}>{alertRuleBusy ? "Saving…" : "Save rule"}</Button>
                <Button size="sm" variant="outline" on:click={() => (editingAlertRule = null)}>Cancel</Button>
              </div>
            </form>
          </Dialog>
        {/if}
        <ConfirmDialog
          open={confirmDeleteAlertRule !== null}
          title="Delete this alert rule?"
          description="Matching events will stop notifying."
          confirmLabel="Delete"
          onConfirm={deleteAlertRule}
          onCancel={() => (confirmDeleteAlertRule = null)}
        />
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if ptab === "sourcemaps"}
    <CardUI.Root class="gap-0">
      <CardUI.Header>
        <CardUI.Title>Source maps</CardUI.Title>
        <CardUI.Description>Upload a <span class="font-mono">.map</span> file per release + bundle URL and minified JS frames resolve to the original source. Re-uploading the same triple replaces it. Maps uploaded without a release act as a fallback.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        <form on:submit={uploadMap} class="grid grid-cols-2 gap-3">
          <div class="space-y-1"><label class="text-xs" for="release-optional-10">Release (optional)</label><Input id="release-optional-10" bind:value={mapRelease} placeholder="1.2.3" /></div>
          <div class="space-y-1"><label class="text-xs" for="bundle-url-11">Bundle URL</label><Input id="bundle-url-11" bind:value={mapBundleUrl} placeholder="https://example.com/static/app.min.js" /></div>
          <div class="col-span-2"><label class="text-xs" for="sourcemap-file">Source map file</label><input id="sourcemap-file" type="file" accept=".map,application/json" class="mt-1 block w-full text-xs" /></div>
          <div class="col-span-2"><Button type="submit" size="sm" disabled={mapBusy}><Upload class="h-4 w-4" /> {mapBusy ? "Uploading…" : "Upload source map"}</Button></div>
        </form>
        {#if maps.length}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each maps as m}
              <div class="flex items-center justify-between gap-2 p-2 font-mono text-xs">
                <span class="truncate">{m.bundleUrl} <span class="text-muted-foreground">· {m.release || "(any release)"} · {(m.sizeBytes / 1024).toFixed(1)} KB</span></span>
                <Button size="sm" variant="outline" on:click={() => (confirmDeleteMap = m.id)}>Delete</Button>
              </div>
            {/each}
          </div>
        {:else}
          <p class="text-xs text-muted-foreground">No source maps uploaded.</p>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if ptab === "logs"}
    <ProjectLogs projectId={id} {navigate} />
        {:else if ptab === "traces"}
    <ProjectTraces projectId={id} {navigate} />
        {:else if ptab === "performance"}
    <ProjectPerformance projectId={id} {navigate} />
        {:else if ptab === "metrics"}
    <ProjectMetrics projectId={id} {navigate} {isAdmin} />
        {:else if ptab === "crons"}
    <ProjectCrons projectId={id} {navigate} />
        {:else if ptab === "repository"}
    <CardUI.Root class="gap-0">
      <CardUI.Header>
        <CardUI.Title>Repository</CardUI.Title>
        <CardUI.Description>Link the codebase so issues can be filed as GitHub, GitLab, Gitea, or Forgejo issues. GitHub and GitLab work out of the box; Gitea/Forgejo need the instance base URL.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        {#if isAdmin}
          <form on:submit={saveRepo} class="space-y-3">
            <div class="grid grid-cols-2 gap-3">
              <div class="space-y-1"><label class="text-xs" for="repo-provider">Provider</label>
                <select id="repo-provider" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={repoForm.provider}>
                  <option value="github">GitHub</option>
                  <option value="gitlab">GitLab</option>
                  <option value="gitea">Gitea</option>
                  <option value="forgejo">Forgejo</option>
                </select>
              </div>
              <div class="space-y-1"><label class="text-xs" for="base-url-blank-provider-defa-12">Base URL (blank = provider default)</label><Input id="base-url-blank-provider-defa-12" bind:value={repoForm.baseUrl} placeholder="https://git.example.com" autocomplete="off" /></div>
              <div class="space-y-1"><label class="text-xs" for="owner-org-13">Owner / org</label><Input id="owner-org-13" bind:value={repoForm.owner} placeholder="acme" autocomplete="off" /></div>
              <div class="space-y-1"><label class="text-xs" for="repository-14">Repository</label><Input id="repository-14" bind:value={repoForm.repo} placeholder="webapp" autocomplete="off" /></div>
              <div class="space-y-1"><label class="text-xs" for="branch-14b">Default branch</label><Input id="branch-14b" bind:value={repoForm.branch} placeholder="main" autocomplete="off" /></div>
              <div class="space-y-1"><label class="text-xs" for="api-token-repo-hastoken-set--15">API token {repo?.hasToken ? "(set — blank keeps it)" : ""}</label><Input id="api-token-repo-hastoken-set--15" type="password" bind:value={repoForm.token} placeholder={repo?.hasToken ? "leave blank to keep" : "token with issue write scope"} autocomplete="off" /></div>
              <div class="space-y-1 col-span-2"><label class="text-xs" for="extra-labels-comma-separated-16">Extra labels (comma separated; added to the instance labels)</label><Input id="extra-labels-comma-separated-16" bind:value={repoForm.labels} placeholder="frontend, regression" autocomplete="off" /></div>
              <div class="space-y-1"><label class="text-xs" for="title-prefix-override-blank--17">Title prefix override (blank = instance default)</label><Input id="title-prefix-override-blank--17" bind:value={repoForm.titlePrefix} placeholder="[Web]" autocomplete="off" /></div>
              <div class="space-y-1"><label class="text-xs" for="description-footer-override--18">Description footer override (blank = instance default)</label><Input id="description-footer-override--18" bind:value={repoForm.footer} placeholder="Filed from the web app" autocomplete="off" /></div>
            </div>
            <div class="flex gap-2">
              <Button type="submit" size="sm" disabled={repoBusy || !repoDirty}>Save</Button>
              {#if repo}
                <Button size="sm" variant="outline" disabled={repoBusy} on:click={testRepo}>Test connection</Button>
                <Button size="sm" variant="outline" on:click={() => (confirmUnlinkRepo = true)}>Unlink</Button>
              {/if}
            </div>
          </form>
          {#if repo}
            <p class="font-mono text-xs text-muted-foreground">Linked: {repo.provider} · {repo.slug} · {repo.effectiveBaseUrl}</p>
          {/if}
          <ConfirmDialog
            open={confirmUnlinkRepo}
            title="Unlink repository?"
            description="Existing external-issue links stay on their issues; new issues just can't be filed until you link again."
            confirmLabel="Unlink"
            onConfirm={unlinkRepo}
            onCancel={() => (confirmUnlinkRepo = false)}
          />
        {:else if repo}
          <p class="font-mono text-xs text-muted-foreground">Linked: {repo.provider} · {repo.slug}</p>
        {:else}
          <p class="text-xs text-muted-foreground">No repository linked. An admin can link one here.</p>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if ptab === "access"}
    {#if isAdmin && access}
      <CardUI.Root class="gap-0">
        <CardUI.Header>
          <CardUI.Title>Access</CardUI.Title>
          <CardUI.Description>Admins see everything. Members need a direct grant below or a team grant (manage teams under Settings → Users & Teams).</CardUI.Description>
        </CardUI.Header>
        <CardUI.Content>
        <div class="space-y-3">
          <div>
            <p class="text-xs text-muted-foreground">Direct members ({access.memberIds.length})</p>
            <div class="mt-1 flex flex-wrap gap-1">
              {#each access.memberIds as uid}
                <span class="inline-flex items-center gap-1 rounded-md bg-muted px-2 py-0.5 text-xs">
                  {accessUsername(uid)}
                  <button class="text-muted-foreground hover:text-foreground" aria-label="Revoke {accessUsername(uid)}" on:click={() => (confirmRevoke = { id: uid, username: accessUsername(uid) })}>✕</button>
                </span>
              {:else}
                <span class="text-xs text-muted-foreground">No direct grants.</span>
              {/each}
            </div>
            <div class="mt-2">
              <Button size="sm" variant="outline" on:click={() => (showGrant = true)}>Grant user</Button>
            </div>
            {#if showGrant}
              <Dialog open={true} title="Grant project access" onClose={() => (showGrant = false)}>
                <div class="space-y-3">
                  <p class="text-xs text-muted-foreground">The user sees this project's dashboard, issues, and events. Admins already have access everywhere; team grants are managed under Settings → Users & Teams.</p>
                  <div class="space-y-1">
                    <label class="text-xs" for="grant-user">User</label>
                    <select id="grant-user" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={grantUserId}>
                      <option value={null}>Pick a user…</option>
                      {#each accessUsers.filter((u) => u.role !== "admin" && !(access?.memberIds ?? []).includes(u.id)) as u}<option value={u.id}>{u.username}</option>{/each}
                    </select>
                  </div>
                  <div class="flex gap-2">
                    <Button size="sm" on:click={grantAccess} disabled={!grantUserId}>Grant access</Button>
                    <Button size="sm" variant="outline" on:click={() => (showGrant = false)}>Cancel</Button>
                  </div>
                </div>
              </Dialog>
            {/if}
            <ConfirmDialog
              open={confirmRevoke !== null}
              title={confirmRevoke ? `Revoke ${confirmRevoke.username}'s access?` : ""}
              description={`“${confirmRevoke?.username}” immediately loses this project's dashboard, issues, and events. Team grants are unaffected.`}
              confirmLabel="Revoke"
              onConfirm={revokeAccess}
              onCancel={() => (confirmRevoke = null)}
            />
          </div>
          <div>
            <p class="text-xs text-muted-foreground">Teams ({access.teams.length})</p>
            <div class="mt-1 flex flex-wrap gap-1">
              {#each access.teams as t}
                <span class="rounded-md bg-muted px-2 py-0.5 text-xs">{t.name} <span class="font-mono text-muted-foreground">{t.slug}</span></span>
              {:else}
                <span class="text-xs text-muted-foreground">No team grants.</span>
              {/each}
            </div>
          </div>
        </div>
        </CardUI.Content>
      </CardUI.Root>
    {/if}
        {/if}
      </div>
    </div>
  </div>
{/if}
