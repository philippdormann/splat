<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api, type SettingsData, type StorageUsage, type AlertRule, type AlertRuleInput, type APIKey, type Integration, type IntegrationInput, type RoutingOverride, type User, type Team, type SecurityPolicy, type AuditLogEntry, type QuotaDefaults, type SSOSettings, type Invitation, type RetentionSettings, type RetentionResponse, type StorageSummary, type ProjectStorage, type StorageAge, type CleanupStatus, type CompactionInfo, type ForgeTemplate, type MCPSettings } from "$lib/api";
  import * as CardUI from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import { Root as Skeleton } from "$lib/components/ui/skeleton/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import { toast } from "svelte-sonner";
  import { copyText } from "$lib/clipboard";
  import { loadPersisted, savePersisted, isStringIn } from "$lib/persisted";
  import { now, formatRelative } from "$lib/time";
  import ConfirmDialog from "$lib/components/ConfirmDialog.svelte";
  import Dialog from "$lib/components/Dialog.svelte";
  import { Bell, KeyRound, Database, SlidersHorizontal, ScrollText, Users, TriangleAlert, ShieldCheck, History, UserPlus, Copy, X, Mail, Trash2, Settings2, Pencil, Search, Loader2, Bot, Fingerprint, Lock } from "lucide-svelte";

  export let navigate: (to: string) => void;

  let tab = loadPersisted<string>("splat.settings.tab", "general", isStringIn(["general", "notifications", "rules", "keys", "mcp", "users", "audit", "storage"]));
  $: savePersisted("splat.settings.tab", tab);
  const tabs = [
    { id: "general", label: "General", icon: SlidersHorizontal },
    { id: "notifications", label: "Notifications", icon: Bell },
    { id: "rules", label: "Alert rules", icon: ScrollText },
    { id: "keys", label: "API keys", icon: KeyRound },
    { id: "mcp", label: "MCP", icon: Bot },
    { id: "users", label: "Users & Teams", icon: Users },
    { id: "audit", label: "Audit log", icon: History },
    { id: "storage", label: "Storage", icon: Database },
  ];

  let data: SettingsData | null = null;
  let error = "";
  let integrations: Integration[] = [];
  let editingIntegration: { id?: number; name: string; provider: string; enabled: boolean; creds: Record<string, any> } | null = null;
  let traceURL = "";
  let forgeForm: ForgeTemplate = { labels: [], titlePrefix: "", footer: "", assigneeMap: {} };
  let forgeLabels = "";
  let forgeAssignees = "";
  let forgeBusy = false;
  let storage: StorageUsage | null = null;
  let storageBusy = "";
  let rules: AlertRule[] = [];
  let projects: { id: number; name: string }[] = [];
  let editingRule: (AlertRuleInput & { id?: number }) | null = null;
  let keys: APIKey[] = [];
  let newKey = {
    name: "",
    projectId: null as number | null,
    scopes: ["read"] as string[],
    pluginPermissions: "",
    expiresAt: "",
  };
  let freshSecret = "";
  let users: User[] = [];
  let teams: Team[] = [];
  let newUser = { username: "", password: "", role: "member", email: "" };
  let newSSOUser = { username: "", email: "", role: "member", subject: "" };
  let newTeam = { name: "", slug: "" };
  let showNewUser = false;
  let showNewTeam = false;
  let showNewKey = false;
  let meUsername = "";
  let meId = 0;
  let invitations: Invitation[] = [];
  let inviteForm = { email: "", username: "", role: "member" };
  let inviteBusy = false;
  let inviteLink: string | null = null;
  let memberToDelete: User | null = null;
  let storageSummary: StorageSummary | null = null;
  let storageProjects: ProjectStorage[] = [];
  let storageAge: StorageAge | null = null;
  let retention: RetentionResponse | null = null;
  let cleanup: CleanupStatus | null = null;
  let compaction: CompactionInfo | null = null;
  let storageQuery = "";
  let showRetention = false;
  let showDeleteData = false;
  let retentionBusy = false;
  let retentionPreview: Record<string, number> | null = null;
  let editingProject: { id: number; name: string } | null = null;
  let projectRetention: { events_days: number | null | undefined; transactions_days: number | null | undefined; logs_days: number | null | undefined; source_maps_days: number | null | undefined; check_ins_days: number | null | undefined; metrics_days: number | null | undefined } = { events_days: undefined, transactions_days: undefined, logs_days: undefined, source_maps_days: undefined, check_ins_days: undefined, metrics_days: undefined };
  let security: SecurityPolicy = { require2fa: false };
  let mcp: MCPSettings = { enabled: false, endpoint: "" };
  let quotaDefaults: QuotaDefaults = { defaultHourly: 5000, defaultDaily: 50000 };
  let ssoSettings: SSOSettings = { enabled: false, name: "", issuer: "", passwordLoginDisabled: false };
  // Save buttons stay disabled until the form differs from the last loaded
  // or saved state; every save*() refreshes its baseline on success so the
  // button disables again right after saving.
  let savedRequire2fa = false;
  let savedMCPEnabled = false;
  let savedSSOPasswordLoginDisabled = false;
  let savedQuotaDefaults: QuotaDefaults = { defaultHourly: 5000, defaultDaily: 50000 };
  let savedTraceURL = "";
  let savedForge: ForgeTemplate = { labels: [], titlePrefix: "", footer: "", assigneeMap: {} };
  let securityBusy = false;
  let mcpBusy = false;
  let ssoBusy = false;
  let quotaBusy = false;
  let traceBusy = false;
  let integrationBusy = false;
  let integrationSnapshot = "";
  let ruleBusy = false;
  let ruleSnapshot = "";
  let resetPwBusy = false;
  let keyBusy = false;
  let userBusy = false;
  let ssoUserBusy = false;
  let teamBusy = false;
  let teamMemberBusy: Record<number, boolean> = {};
  let teamProjectBusy: Record<number, boolean> = {};
  let retentionDefaultsSnapshot = "";
  let retentionProjectSnapshot = "";
  let auditEntries: AuditLogEntry[] = [];
  let auditTotal = 0;
  let auditOffset = 0;
  let auditFilter = "";
  let auditBusy = false;
  const auditPageSize = 50;

  async function loadAudit() {
    auditBusy = true;
    try {
      const res = await api.auditLog({ action: auditFilter.trim() || undefined, limit: auditPageSize, offset: auditOffset });
      auditEntries = res.entries;
      auditTotal = res.total;
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not load audit log.");
    } finally {
      auditBusy = false;
    }
  }

  function auditPage(delta: number) {
    auditOffset = Math.max(0, auditOffset + delta * auditPageSize);
    loadAudit();
  }
  let resetPw: { id: number; username: string; password: string } | null = null;
  let teamAddUser: Record<number, number | null> = {};
  let teamAddProject: Record<number, number | null> = {};

  function isQuotaValue(v: unknown): boolean {
    return typeof v === "number" && Number.isInteger(v) && v >= 0;
  }

  function sameStrings(a: string[], b: string[]): boolean {
    return a.length === b.length && a.every((s, i) => s === b[i]);
  }

  function sameStringMap(a: Record<string, string>, b: Record<string, string>): boolean {
    const keys = Object.keys(a);
    return keys.length === Object.keys(b).length && keys.every((k) => a[k] === b[k]);
  }

  function retentionWindowValid(v: number | null | undefined): boolean {
    return v === null || v === undefined || (Number.isInteger(v) && v >= 1);
  }

  $: ssoDirty = ssoSettings.passwordLoginDisabled !== savedSSOPasswordLoginDisabled;
  $: quotaDefaultsValid = isQuotaValue(quotaDefaults.defaultHourly) && isQuotaValue(quotaDefaults.defaultDaily);
  $: quotaDefaultsDirty = quotaDefaultsValid && (quotaDefaults.defaultHourly !== savedQuotaDefaults.defaultHourly || quotaDefaults.defaultDaily !== savedQuotaDefaults.defaultDaily);
  $: traceDirty = traceURL !== savedTraceURL;
  $: forgeDirty = !sameStrings(parseLines(forgeLabels), savedForge.labels) || forgeForm.titlePrefix !== savedForge.titlePrefix || forgeForm.footer !== savedForge.footer || !sameStringMap(parseAssigneeMap(forgeAssignees), savedForge.assigneeMap);
  $: integrationDirty = !!editingIntegration && JSON.stringify(editingIntegration) !== integrationSnapshot;
  $: ruleDirty = !!editingRule && JSON.stringify(editingRule) !== ruleSnapshot;
  $: retentionDirty = retention ? (editingProject ? JSON.stringify(projectRetention) !== retentionProjectSnapshot : JSON.stringify(retention.settings.defaults) !== retentionDefaultsSnapshot) : false;
  $: retentionValid = retention ? (editingProject ? Object.values(projectRetention).every(retentionWindowValid) : Object.values(retention.settings.defaults).every(retentionWindowValid)) : false;

  function usernameOf(id: number): string {
    return users.find((u) => u.id === id)?.username ?? `User ${id}`;
  }

  const allScopes = ["ingest", "read", "write", "releases", "tokens:create"];
  const providers = ["telegram", "slack", "discord", "teams", "sheets", "smtp", "generic", "mattermost"];

  function credSummary(i: Integration): string {
    const c = (i.credentials ?? {}) as Record<string, any>;
    switch (i.provider) {
      case "telegram": return String(c.default_chat_id ?? "");
      case "slack": case "discord": case "teams": case "sheets": case "generic": case "mattermost": return String(c.url ?? "");
      case "smtp": return String(c.host ?? "");
      default: return "";
    }
  }

  function newIntegration() {
    editingIntegration = { name: "", provider: "telegram", enabled: true, creds: {} };
    integrationSnapshot = JSON.stringify(editingIntegration);
  }

  function editIntegration(i: Integration) {
    editingIntegration = { id: i.id, name: i.name, provider: i.provider, enabled: i.enabled, creds: { ...((i.credentials ?? {}) as Record<string, any>) } };
    integrationSnapshot = JSON.stringify(editingIntegration);
  }

  async function saveIntegration(e: Event) {
    e.preventDefault();
    if (!editingIntegration || integrationBusy || !integrationDirty) return;
    integrationBusy = true;
    const input: IntegrationInput = { name: editingIntegration.name, provider: editingIntegration.provider, enabled: editingIntegration.enabled, credentials: editingIntegration.creds };
    try {
      if (editingIntegration.id) {
        await api.updateIntegration(editingIntegration.id, input);
        toast.success("Integration updated.");
      } else {
        await api.createIntegration(input);
        toast.success("Integration created.");
      }
      editingIntegration = null;
      integrations = await api.integrations();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save integration.");
    } finally {
      integrationBusy = false;
    }
  }

  async function deleteIntegration(id: number) {
    confirmBox = {
      title: "Delete this integration?",
      description: "Rules linked to it will skip the deleted destination.",
      label: "Delete",
      run: async () => {
        await api.deleteIntegration(id);
        integrations = await api.integrations();
        rules = await api.rules();
        toast.success("Integration deleted.");
      },
    };
  }

  async function testIntegration(id: number, override?: RoutingOverride) {
    try {
      const r = await api.testIntegration(id, override);
      if (r.ok) toast.success(r.message);
      else toast.error(r.message);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Test failed.");
    }
  }

  function formatBytes(n: number): string {
    if (n < 1024) return `${n} B`;
    const units = ["KB", "MB", "GB", "TB"];
    let v = n / 1024;
    let u = 0;
    while (v >= 1024 && u < units.length - 1) {
      v /= 1024;
      u++;
    }
    return `${v.toFixed(1)} ${units[u]}`;
  }

  async function loadStorage() {
    try {
      storage = await api.storage();
    } catch (e) {
      toast.error(`Could not load storage usage: ${e instanceof Error ? e.message : e}`);
    }
  }

  async function runSweep() {
    storageBusy = "sweep";
    try {
      const r = await api.storageSweep();
      toast.success(`Retention sweep cleaned ${r.deleted} row(s) (events, logs, traces).`);
      await loadStorage();
    } catch (e) {
      toast.error(`Sweep failed: ${e instanceof Error ? e.message : e}`);
    } finally {
      storageBusy = "";
    }
  }

  function runCompact() {
    confirmBox = {
      title: "Compact database?",
      description: `Rewrites the database once to enable incremental auto-vacuum. Needs about ${formatBytes(compaction?.sizeBytes ?? 0)} free disk space. Future cleanups then return freed pages without a rewrite.`,
      label: "Compact database",
      run: async () => {
        storageBusy = "compact";
        try {
          cleanup = await api.compact();
          toast.success("Compaction started in the background.");
          pollCleanup(true);
        } catch (e) {
          toast.error(e instanceof Error ? e.message : "Could not start compaction.");
        } finally {
          storageBusy = "";
        }
      },
    };
  }

  onMount(async () => {
    try {
      data = await api.settings();
      traceURL = data.traceURLTemplate;
      const tpl = data.forgeTemplate;
      forgeForm = {
        labels: tpl?.labels ?? [],
        titlePrefix: tpl?.titlePrefix ?? "",
        footer: tpl?.footer ?? "",
        assigneeMap: tpl?.assigneeMap ?? {},
      };
      forgeLabels = forgeForm.labels.join(", ");
      forgeAssignees = Object.entries(forgeForm.assigneeMap).map(([u, gh]) => `${u}=${gh}`).join("\n");
      savedForge = { labels: [...forgeForm.labels], titlePrefix: forgeForm.titlePrefix, footer: forgeForm.footer, assigneeMap: { ...forgeForm.assigneeMap } };
      savedTraceURL = traceURL;
      await loadStorage();
      integrations = await api.integrations();
      rules = await api.rules();
      projects = await api.projects();
      keys = await api.apiKeys();
      try {
        users = await api.users();
        teams = await api.teams();
        security = await api.security();
        savedRequire2fa = security.require2fa;
        mcp = await api.mcpSettings();
        savedMCPEnabled = mcp.enabled;
        quotaDefaults = await api.quotaDefaults();
        savedQuotaDefaults = { ...quotaDefaults };
        ssoSettings = await api.ssoSettings();
        savedSSOPasswordLoginDisabled = ssoSettings.passwordLoginDisabled;
        const me = await api.me();
        meUsername = me.username ?? "";
        meId = (users.find((u) => u.username === meUsername)?.id ?? 0);
        await reloadInvites();
        await loadStorageFigures();
        if (tab === "audit") loadAudit();
      } catch (e) {
        toast.error(`Could not load users/teams: ${e instanceof Error ? e.message : e}`);
      }
    } catch (e) {
      error = e instanceof Error ? e.message : "Failed to load settings.";
    }
  });

  async function saveTracing(e: Event) {
    e.preventDefault();
    if (traceBusy || !traceDirty) return;
    traceBusy = true;
    try {
      data = await api.saveTracing(traceURL);
      savedTraceURL = data.traceURLTemplate;
      toast.success("Tracing settings saved.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save tracing settings.");
    } finally {
      traceBusy = false;
    }
  }

  function parseLines(input: string): string[] {
    return input.split(/[\n,]/).map((s) => s.trim()).filter(Boolean);
  }

  function parseAssigneeMap(input: string): Record<string, string> {
    const assigneeMap: Record<string, string> = {};
    for (const line of input.split("\n")) {
      const idx = line.indexOf("=");
      if (idx < 1) continue;
      const splat = line.slice(0, idx).trim();
      const login = line.slice(idx + 1).trim();
      if (splat && login) assigneeMap[splat] = login;
    }
    return assigneeMap;
  }

  async function saveForge(e: Event) {
    e.preventDefault();
    if (forgeBusy || !forgeDirty) return;
    forgeBusy = true;
    try {
      data = await api.saveForgeTemplate({
        labels: parseLines(forgeLabels),
        titlePrefix: forgeForm.titlePrefix,
        footer: forgeForm.footer,
        assigneeMap: parseAssigneeMap(forgeAssignees),
      });
      forgeForm = data.forgeTemplate;
      // Rewrite the inputs from the saved template so cosmetic-only edits
      // (spacing, ordering) read as clean again.
      forgeLabels = forgeForm.labels.join(", ");
      forgeAssignees = Object.entries(forgeForm.assigneeMap).map(([u, gh]) => `${u}=${gh}`).join("\n");
      savedForge = { labels: [...forgeForm.labels], titlePrefix: forgeForm.titlePrefix, footer: forgeForm.footer, assigneeMap: { ...forgeForm.assigneeMap } };
      toast.success("Forge issue template saved.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save forge template.");
    } finally {
      forgeBusy = false;
    }
  }

  function projectName(pid: number | null): string {
    if (pid === null || pid === undefined) return "All projects";
    return projects.find((p) => p.id === pid)?.name ?? `Project ${pid}`;
  }

  function ruleLinkLabel(l: { integrationId: number; integrationName?: string; provider?: string }): string {
    return l.integrationName ? `${l.integrationName} (${l.provider})` : `integration ${l.integrationId}`;
  }

  function getOverride(id: number, field: string): string {
    const o = ruleOverride(id) as unknown as Record<string, unknown>;
    const v = o[field];
    return typeof v === "string" ? v : "";
  }

  function setOverride(id: number, field: string, value: string) {
    const o = ruleOverride(id) as unknown as Record<string, unknown>;
    o[field] = value;
  }

  function newRule() {
    editingRule = { name: "", projectId: null, environment: "", notifyNewIssue: true, notifyThreshold: 0, notifyReopened: true, notifyNewEvent: false, cooldownSeconds: 300, integrations: [] };
    ruleSnapshot = JSON.stringify(editingRule);
  }

  function editRule(r: AlertRule) {
    editingRule = { id: r.id, name: r.name, projectId: r.projectId, environment: r.environment, notifyNewIssue: r.notifyNewIssue, notifyThreshold: r.notifyThreshold, notifyReopened: r.notifyReopened, notifyNewEvent: r.notifyNewEvent, cooldownSeconds: r.cooldownSeconds, integrations: (r.integrations ?? []).map((l) => ({ integrationId: l.integrationId, routingOverride: { ...(l.routingOverride ?? {}) } })) };
    ruleSnapshot = JSON.stringify(editingRule);
  }

  async function saveRule(e: Event) {
    e.preventDefault();
    if (!editingRule || ruleBusy || !ruleDirty) return;
    ruleBusy = true;
    normalizeIntegrations();
    try {
      const { id, ...input } = editingRule;
      if (id) {
        await api.updateRule(id, input);
        toast.success("Rule updated.");
      } else {
        await api.createRule(input);
        toast.success("Rule created.");
      }
      editingRule = null;
      rules = await api.rules();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save rule.");
    } finally {
      ruleBusy = false;
    }
  }

  async function deleteRule(id: number) {
    confirmBox = {
      title: "Delete this alert rule?",
      description: "Matching events will stop notifying on the rule's integrations.",
      label: "Delete",
      run: async () => {
        await api.deleteRule(id);
        rules = await api.rules();
        toast.success("Rule deleted.");
      },
    };
  }

  function toggleRuleIntegration(id: number) {
    if (!editingRule) return;
    const list = editingRule.integrations ?? [];
    if (list.some((l) => l.integrationId === id)) {
      editingRule.integrations = list.filter((l) => l.integrationId !== id);
    } else {
      editingRule.integrations = [...list, { integrationId: id, routingOverride: {} }];
    }
  }

  function ruleOverride(id: number): RoutingOverride {
    const l = (editingRule?.integrations ?? []).find((x) => x.integrationId === id);
    if (!l) return {};
    if (!l.routingOverride) l.routingOverride = {};
    return l.routingOverride;
  }

  function toString(id: number): string {
    const v = ruleOverride(id).to;
    return Array.isArray(v) ? v.join(", ") : (v ?? "");
  }

  function setToString(id: number, s: string) {
    const o = ruleOverride(id);
    o.to = s.split(",").map((x) => x.trim()).filter(Boolean);
  }

  // Normalize UI string inputs into API shape before save (smtp to may come back as string).
  function normalizeIntegrations() {
    if (!editingRule?.integrations) return;
    for (const l of editingRule.integrations) {
      const o = l.routingOverride as unknown as Record<string, unknown>;
      if (typeof o.to === "string") {
        o.to = (o.to as string).split(",").map((x: string) => x.trim()).filter(Boolean);
      }
    }
  }

  function toggleScope(scope: string) {
    newKey.scopes = newKey.scopes.includes(scope)
      ? newKey.scopes.filter((s) => s !== scope)
      : [...newKey.scopes, scope];
  }

  async function createKey(e: Event) {
    e.preventDefault();
    if (keyBusy) return;
    keyBusy = true;
    try {
      let expires = newKey.expiresAt.trim();
      // Accept a plain date as shorthand for midnight UTC.
      if (/^\d{4}-\d{2}-\d{2}$/.test(expires)) expires += "T00:00:00Z";
      const perms = newKey.pluginPermissions
        .split(",")
        .map((p) => p.trim())
        .filter(Boolean);
      const k = await api.createAPIKey({
        name: newKey.name,
        projectId: newKey.projectId,
        scopes: newKey.scopes,
        pluginPermissions: perms,
        expiresAt: expires || undefined,
      });
      freshSecret = k.secret ?? "";
      keys = await api.apiKeys();
      showNewKey = false;
      newKey = { name: "", projectId: null, scopes: ["read"], pluginPermissions: "", expiresAt: "" };
      toast.success("API key created — copy the secret now, it will never be shown again.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not create API key.");
    } finally {
      keyBusy = false;
    }
  }

  async function rotateKey(id: number) {
    confirmBox = {
      title: "Rotate this key?",
      description: "The old secret stops working immediately. Copy the new secret once it appears.",
      label: "Rotate",
      run: async () => {
        const k = await api.rotateAPIKey(id);
        freshSecret = k.secret ?? "";
        keys = await api.apiKeys();
        toast.success("Key rotated — copy the new secret now.");
      },
    };
  }

  async function revokeKey(id: number) {
    confirmBox = {
      title: "Revoke this key?",
      description: "The secret stops working immediately. This cannot be undone — rotate instead if you just need a fresh secret.",
      label: "Revoke",
      run: async () => {
        await api.revokeAPIKey(id);
        keys = await api.apiKeys();
        toast.success("Key revoked.");
      },
    };
  }

  async function deleteKey(id: number) {
    confirmBox = {
      title: "Permanently delete this key?",
      description: "The key and its usage history disappear. Revoke instead if you might need it back.",
      label: "Delete",
      run: async () => {
        await api.deleteAPIKey(id);
        keys = await api.apiKeys();
        toast.success("Key deleted.");
      },
    };
  }

  async function copySecret() {
    if (await copyText(freshSecret)) {
      toast.success("Secret copied to clipboard.");
    } else {
      toast.error("Copy failed — select the secret above to copy manually.");
    }
  }

  async function reloadUsersTeams() {
    users = await api.users();
    teams = await api.teams();
    await reloadInvites();
  }

  async function createUser(e: Event) {
    e.preventDefault();
    if (userBusy) return;
    userBusy = true;
    try {
      await api.createUser(newUser);
      newUser = { username: "", password: "", role: "member", email: "" };
      showNewUser = false;
      await reloadUsersTeams();
      toast.success("User created.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not create user.");
    } finally {
      userBusy = false;
    }
  }

  async function createSSOUser(e: Event) {
    e.preventDefault();
    if (ssoUserBusy) return;
    ssoUserBusy = true;
    try {
      await api.createSSOUser({ ...newSSOUser, subject: newSSOUser.subject.trim() || undefined });
      newSSOUser = { username: "", email: "", role: "member", subject: "" };
      await reloadUsersTeams();
      toast.success("SSO account created. It can sign in on its first SSO login.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not create SSO account.");
    } finally {
      ssoUserBusy = false;
    }
  }

  async function deleteUser(id: number, username: string) {
    confirmBox = {
      title: `Delete user “${username}”?`,
      description: "Their sessions end immediately and their grants disappear.",
      label: "Delete",
      run: async () => {
        await api.deleteUser(id);
        await reloadUsersTeams();
        toast.success("User deleted.");
      },
    };
  }

  async function changeRole(id: number, username: string, role: string) {
    // Demotion is impossible server-side; the select only ever offers
    // promotion, which deserves an explicit confirmation.
    if (role !== "admin") return;
    confirmBox = {
      title: `Promote “${username}” to admin?`,
      description: "Admins bypass every access check and can manage users, teams, keys, and all projects. This cannot be undone by demotion.",
      label: "Promote to admin",
      run: async () => {
        await api.setUserRole(id, role);
        await reloadUsersTeams();
        toast.success("User promoted.");
      },
    };
  }

  async function saveResetPassword(e: Event) {
    e.preventDefault();
    if (!resetPw || resetPwBusy || resetPw.password.length < 8) return;
    resetPwBusy = true;
    try {
      await api.setUserPassword(resetPw.id, resetPw.password);
      resetPw = null;
      toast.success("Password reset.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not reset password.");
    } finally {
      resetPwBusy = false;
    }
  }

  function resetUser2fa(id: number, username: string) {
    confirmBox = {
      title: `Reset two-factor authentication for “${username}”?`,
      description: "Their authenticator and all recovery codes stop working immediately. At their next sign-in they set up a fresh second factor.",
      label: "Reset 2FA",
      run: async () => {
        await api.resetUser2fa(id);
        await reloadUsersTeams();
        toast.success("Two-factor authentication reset.");
      },
    };
  }

  function resetUserPasskeys(id: number, username: string) {
    confirmBox = {
      title: `Reset passkeys for “${username}”?`,
      description: "All their passkeys and passkey recovery codes stop working and password sign-in is restored. Ask them to set a new password before signing in again.",
      label: "Reset passkeys",
      run: async () => {
        await api.resetUserPasskeys(id);
        await reloadUsersTeams();
        toast.success("Passkeys reset. Set a new password for this user.");
      },
    };
  }

  function formatNum(n: number): string {
    if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`;
    if (n >= 1000) return `${(n / 1000).toFixed(1)}k`;
    return String(n);
  }
  function roleBadge(role: string): string {
    if (role === "admin") return "bg-primary text-primary-foreground";
    if (role === "viewer") return "bg-muted text-muted-foreground";
    return "bg-muted text-foreground";
  }
  function isLocked(u: User): boolean {
    return u.username === meUsername || u.isPrimary === true;
  }
  function lockedRoleLabel(u: User): string {
    if (u.isPrimary && u.username === meUsername) return "Primary (you)";
    if (u.isPrimary) return "Primary account";
    return "Your account";
  }
  function lockedRoleTitle(u: User): string {
    if (u.isPrimary && u.username === meUsername) return "The primary account cannot be demoted or removed, and you cannot change your own role.";
    if (u.isPrimary) return "The primary account cannot be demoted or removed.";
    return "You cannot change your own role.";
  }

  async function reloadInvites() {
    try { invitations = await api.invitations(); } catch { invitations = []; }
  }

  async function createInvite(e: Event) {
    e.preventDefault();
    inviteBusy = true;
    inviteLink = null;
    try {
      const inv = await api.createInvitation(inviteForm);
      inviteForm = { email: "", username: "", role: "member" };
      await reloadInvites();
      const link = `${window.location.origin}/invite/${inv.token}`;
      inviteLink = link;
      try {
        await navigator.clipboard.writeText(link);
        toast.success("Invite created — link copied to clipboard.");
      } catch {
        toast.success("Invite created — copy the link below.");
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not create invite.");
    } finally {
      inviteBusy = false;
    }
  }

  async function revokeInvite(token: string, email: string) {
    confirmBox = {
      title: `Revoke invite for “${email}”?`,
      description: "The link stops working immediately.",
      label: "Revoke",
      run: async () => {
        await api.revokeInvitation(token);
        await reloadInvites();
        toast.success("Invitation revoked.");
      },
    };
  }

  function confirmDeleteMember(u: User) { memberToDelete = u; }
  async function runDeleteMember() {
    if (!memberToDelete) return;
    const m = memberToDelete;
    try {
      await api.deleteUser(m.id);
      memberToDelete = null;
      await reloadUsersTeams();
      toast.success(`Removed ${m.username}.`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not remove user.");
    }
  }

  async function setRole(u: User, role: string) {
    if (role === u.role) return;
    try {
      await api.setUserRole(u.id, role);
      await reloadUsersTeams();
      toast.success(`${u.username} is now ${role}.`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not change role.");
    }
  }

  async function loadStorageFigures() {
    try {
      const [sum, projs, age, ret, status, comp] = await Promise.all([
        api.storageSummary(), api.storageProjects(), api.storageAge(), api.storageRetention(), api.cleanupStatus(), api.compaction(),
      ]);
      storageSummary = sum; storageProjects = projs; storageAge = age; retention = ret; cleanup = status; compaction = comp;
    } catch (e) {
      toast.error(`Could not load storage: ${e instanceof Error ? e.message : e}`);
    }
  }

  // Cleanup polling must die with the page: an unmanaged timer chain
  // kept firing every 2s against the destroyed component forever when
  // a job wedged, and stacked up across visits. Back off while running
  // and skip fetches on hidden tabs.
  let cleanupTimer: ReturnType<typeof setTimeout>;
  let cleanupDelay = 2000;
  let pageDestroyed = false;
  onDestroy(() => {
    pageDestroyed = true;
    clearTimeout(cleanupTimer);
  });

  async function pollCleanup(fresh = false) {
    if (fresh) cleanupDelay = 2000;
    if (pageDestroyed) return;
    if (!document.hidden) {
      try { cleanup = await api.cleanupStatus(); } catch { /* keep last */ }
    }
    if (pageDestroyed) return;
    if (cleanup?.state === "running") {
      cleanupTimer = setTimeout(() => pollCleanup(), cleanupDelay);
      cleanupDelay = Math.min(Math.round(cleanupDelay * 1.5), 15000);
    } else if (retention) loadStorageFigures();
  }

  async function runRetentionNow() {
    retentionBusy = true;
    try {
      cleanup = await api.runRetention();
      toast.success("Cleanup started in the background.");
      pollCleanup(true);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not start cleanup.");
    } finally {
      retentionBusy = false;
    }
  }

  async function saveRetentionSettings() {
    if (!retention || retentionBusy || !retentionDirty || !retentionValid) return;
    retentionBusy = true;
    try {
      if (editingProject) {
        if (!retention.settings.overrides) retention.settings.overrides = [];
        const idx = retention.settings.overrides.findIndex((o) => o.project_id === editingProject!.id);
        const row = {
          project_id: editingProject.id,
          events_days: projectRetention.events_days === undefined ? retention.settings.defaults.events_days : projectRetention.events_days,
          transactions_days: projectRetention.transactions_days === undefined ? retention.settings.defaults.transactions_days : projectRetention.transactions_days,
          logs_days: projectRetention.logs_days === undefined ? retention.settings.defaults.logs_days : projectRetention.logs_days,
          source_maps_days: projectRetention.source_maps_days === undefined ? retention.settings.defaults.source_maps_days : projectRetention.source_maps_days,
          check_ins_days: projectRetention.check_ins_days === undefined ? retention.settings.defaults.check_ins_days : projectRetention.check_ins_days,
          metrics_days: projectRetention.metrics_days === undefined ? retention.settings.defaults.metrics_days : projectRetention.metrics_days,
        };
        if (idx >= 0) retention.settings.overrides[idx] = row;
        else retention.settings.overrides.push(row);
      }
      retention = await api.saveRetention(retention.settings);
      retentionPreview = await api.previewRetention(retention.settings);
      showRetention = false; editingProject = null;
      toast.success("Retention saved. Next cleanup applies it.");
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not save retention.");
    } finally {
      retentionBusy = false;
    }
  }

  function setDefaultDays(key: keyof RetentionSettings["defaults"], raw: string) {
    if (!retention) return;
    retention.settings.defaults[key] = raw === "" ? null : Math.max(1, parseInt(raw, 10));
    previewRetention();
  }

  function setProjectDays(key: keyof typeof projectRetention, raw: string) {
    projectRetention[key] = raw === "" ? null : Math.max(1, parseInt(raw, 10));
  }

  async function previewRetention() {
    if (!retention) return;
    try { retentionPreview = await api.previewRetention(retention.settings); }
    catch { retentionPreview = null; }
  }

  function openRetention(project?: { id: number; name: string }) {
    editingProject = project ?? null;
    if (project && retention) {
      const o = (retention.settings.overrides ?? []).find((x) => x.project_id === project.id);
      projectRetention = {
        events_days: o ? o.events_days : retention.settings.defaults.events_days,
        transactions_days: o ? o.transactions_days : retention.settings.defaults.transactions_days,
        logs_days: o ? o.logs_days : retention.settings.defaults.logs_days,
        source_maps_days: o ? o.source_maps_days : retention.settings.defaults.source_maps_days,
        check_ins_days: o ? o.check_ins_days : retention.settings.defaults.check_ins_days,
        metrics_days: o ? o.metrics_days : retention.settings.defaults.metrics_days,
      };
    }
    retentionDefaultsSnapshot = retention ? JSON.stringify(retention.settings.defaults) : "";
    retentionProjectSnapshot = JSON.stringify(projectRetention);
    retentionPreview = null;
    showRetention = true;
    previewRetention();
  }

  function retentionLabel(days: number | null | undefined, fallback: number | null): string {
    const v = days === undefined ? fallback : days;
    return v === null || v === undefined ? "forever" : `${v}d`;
  }

  // No Save button: toggling the checkbox asks for confirmation first and
  // saves immediately on confirm. Cancel (or a failed save) rolls the
  // checkbox back to the last saved value via confirmBox.rollback.
  function toggleRequire2fa(e: Event) {
    const next = (e.currentTarget as HTMLInputElement).checked;
    if (securityBusy || confirmBox) {
      security.require2fa = savedRequire2fa;
      return;
    }
    confirmBox = {
      title: next ? "Require two-factor authentication for all logins?" : "Disable two-factor enforcement?",
      description: next
        ? "Every password sign-in will continue to an authenticator code, and users without a factor enroll one before their session is issued. API keys are unaffected."
        : "Password sign-ins will no longer require an authenticator code. Users keep any enrolled factors, but sign-in accepts passwords alone.",
      label: next ? "Require 2FA" : "Disable enforcement",
      variant: next ? "default" : "destructive",
      rollback: () => {
        security.require2fa = savedRequire2fa;
      },
      run: async () => {
        securityBusy = true;
        try {
          security = await api.saveSecurity(next);
          savedRequire2fa = security.require2fa;
          toast.success(next ? "Two-factor authentication is now required for every login." : "Two-factor enforcement disabled.");
        } finally {
          securityBusy = false;
        }
      },
    };
  }

  // No Save button: toggling the checkbox saves immediately, and a failed
  // save rolls the checkbox back to the last saved value.
  async function toggleMCP(e: Event) {
    const next = (e.currentTarget as HTMLInputElement).checked;
    if (mcpBusy) {
      mcp.enabled = savedMCPEnabled;
      return;
    }
    mcpBusy = true;
    try {
      mcp = await api.saveMCPSettings(next);
      savedMCPEnabled = mcp.enabled;
      toast.success(next ? "MCP endpoint enabled at /mcp." : "MCP endpoint disabled — /mcp returns 404.");
    } catch (err) {
      mcp.enabled = savedMCPEnabled;
      toast.error(err instanceof Error ? err.message : "Could not save MCP settings.");
    } finally {
      mcpBusy = false;
    }
  }

  async function saveQuotaDefaults(e: Event) {
    e.preventDefault();
    if (quotaBusy || !quotaDefaultsDirty) return;
    quotaBusy = true;
    try {
      quotaDefaults = await api.saveQuotaDefaults(quotaDefaults);
      savedQuotaDefaults = { ...quotaDefaults };
      toast.success("Default quotas saved. Projects without overrides inherit them.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save quotas.");
    } finally {
      quotaBusy = false;
    }
  }

  async function saveSSO(e: Event) {
    e.preventDefault();
    if (ssoSettings.passwordLoginDisabled && !ssoSettings.enabled) return;
    if (ssoBusy || !ssoDirty) return;
    ssoBusy = true;
    try {
      ssoSettings = await api.saveSSOSettings(ssoSettings.passwordLoginDisabled);
      savedSSOPasswordLoginDisabled = ssoSettings.passwordLoginDisabled;
      toast.success(ssoSettings.passwordLoginDisabled ? "Password login disabled — sign-in is SSO-only." : "Password login enabled.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not save SSO settings.");
    } finally {
      ssoBusy = false;
    }
  }

  async function createTeam(e: Event) {
    e.preventDefault();
    if (teamBusy) return;
    teamBusy = true;
    try {
      await api.createTeam(newTeam);
      newTeam = { name: "", slug: "" };
      showNewTeam = false;
      await reloadUsersTeams();
      toast.success("Team created.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not create team.");
    } finally {
      teamBusy = false;
    }
  }

  async function deleteTeam(id: number, name: string) {
    confirmBox = {
      title: `Delete team “${name}”?`,
      description: "Memberships and project grants through this team disappear. Users keep direct grants.",
      label: "Delete",
      run: async () => {
        await api.deleteTeam(id);
        await reloadUsersTeams();
        toast.success("Team deleted.");
      },
    };
  }

  async function addTeamMember(teamId: number) {
    const userId = teamAddUser[teamId];
    if (!userId || teamMemberBusy[teamId]) return;
    teamMemberBusy = { ...teamMemberBusy, [teamId]: true };
    try {
      await api.addTeamMember(teamId, userId);
      await reloadUsersTeams();
      toast.success("Member added.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not add member.");
    } finally {
      teamMemberBusy = { ...teamMemberBusy, [teamId]: false };
    }
  }

  async function removeTeamMember(teamId: number, teamName: string, userId: number) {
    confirmBox = {
      title: `Remove ${usernameOf(userId)} from “${teamName}”?`,
      description: "They lose every project grant they held through this team (direct grants are kept).",
      label: "Remove",
      run: async () => {
        await api.removeTeamMember(teamId, userId);
        await reloadUsersTeams();
        toast.success("Member removed.");
      },
    };
  }

  async function grantTeamProject(teamId: number) {
    const projectId = teamAddProject[teamId];
    if (!projectId || teamProjectBusy[teamId]) return;
    teamProjectBusy = { ...teamProjectBusy, [teamId]: true };
    try {
      await api.grantTeamProject(teamId, projectId);
      await reloadUsersTeams();
      toast.success("Project granted.");
    } catch (err) {
      toast.error(err instanceof Error ? err.message : "Could not grant project.");
    } finally {
      teamProjectBusy = { ...teamProjectBusy, [teamId]: false };
    }
  }

  async function revokeTeamProject(teamId: number, teamName: string, projectId: number) {
    confirmBox = {
      title: `Revoke ${projectName(projectId)} from “${teamName}”?`,
      description: "Every member who held this project only through the team loses access immediately.",
      label: "Revoke",
      run: async () => {
        await api.revokeTeamProject(teamId, projectId);
        await reloadUsersTeams();
        toast.success("Grant revoked.");
      },
    };
  }

  // Single shared confirmation dialog for every destructive action below.
  // rollback (when set) also runs when run() fails, so pending UI state
  // tied to the unconfirmed action — e.g. a just-toggled checkbox — resets.
  let confirmBox: { title: string; description: string; label: string; variant?: "destructive" | "default"; rollback?: () => void; run: () => Promise<void> } | null = null;
  let confirmBusy = false;

  function cancelConfirm() {
    if (confirmBusy || !confirmBox) return;
    const box = confirmBox;
    confirmBox = null;
    box.rollback?.();
  }

  async function runConfirm() {
    if (!confirmBox) return;
    const box = confirmBox;
    confirmBusy = true;
    try {
      await box.run();
    } catch (e) {
      box.rollback?.();
      toast.error(e instanceof Error ? e.message : "Action failed.");
    } finally {
      confirmBusy = false;
      if (confirmBox === box) confirmBox = null;
    }
  }
</script>

<div class="w-full space-y-4">
  <div>
    <h1 class="text-2xl font-semibold tracking-tight">Settings</h1>
    <p class="text-muted-foreground mt-1 text-sm">Instance configuration and access</p>
  </div>
  {#if error}
    <Alert.Root variant="destructive">
      <TriangleAlert />
      <Alert.Title>Couldn't load settings</Alert.Title>
      <Alert.Description>{error}</Alert.Description>
    </Alert.Root>
  {/if}

  <ConfirmDialog
    open={confirmBox !== null}
    title={confirmBox ? confirmBox.title : ""}
    description={confirmBox ? confirmBox.description : ""}
    confirmLabel={confirmBox ? confirmBox.label : ""}
    variant={confirmBox?.variant ?? "destructive"}
    busy={confirmBusy}
    onConfirm={runConfirm}
    onCancel={cancelConfirm}
  />
  {#if !data}
    <CardUI.Root>
      <CardUI.Content class="space-y-2 pt-6" role="status" aria-label="Loading settings">
        <Skeleton class="h-40 w-full" />
        <Skeleton class="h-40 w-full" />
      </CardUI.Content>
    </CardUI.Root>
  {:else}
    <div class="flex flex-col gap-4 md:flex-row">
      <nav aria-label="Settings sections" class="flex shrink-0 gap-1 overflow-x-auto md:w-48 md:flex-col">
        {#each tabs as t}
          <button
            class={"flex items-center gap-2 whitespace-nowrap rounded-md px-3 py-2 text-sm font-medium transition-colors " + (tab === t.id ? "bg-primary text-primary-foreground" : "text-muted-foreground hover:bg-muted hover:text-foreground")}
            aria-current={tab === t.id ? "location" : undefined}
            on:click={() => { tab = t.id; if (t.id === "audit") { auditOffset = 0; loadAudit(); } }}
          >
            <svelte:component this={t.icon} class="h-4 w-4" />
            {t.label}
          </button>
        {/each}
      </nav>
      <div class="min-w-0 flex-1 space-y-4">
        {#if tab === "general"}
    <div class="grid gap-4 xl:grid-cols-2">
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title class="flex items-center gap-2"><ShieldCheck class="size-4" /> Two-factor enforcement</CardUI.Title>
        <CardUI.Description>When required, every password sign-in continues to an authenticator code, and users without a factor enroll one before their session is issued. API keys are unaffected.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <div class="flex flex-wrap items-center gap-3">
        <label class="flex items-center gap-2 text-sm"><input type="checkbox" bind:checked={security.require2fa} disabled={securityBusy} on:change={toggleRequire2fa} /> Require two-factor authentication for all logins</label>
      </div>
      </CardUI.Content>
    </CardUI.Root>
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Default ingestion quotas</CardUI.Title>
        <CardUI.Description>Spike protection inherited by projects without overrides. 0 disables a window. Counts stored error events over trailing hour/day windows.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <form on:submit={saveQuotaDefaults} class="flex flex-wrap items-end gap-3">
        <div class="space-y-1"><label class="text-xs" for="events-per-hour-0-unlimited-1">Events per hour (0 = unlimited)</label><Input id="events-per-hour-0-unlimited-1" type="number" min="0" bind:value={quotaDefaults.defaultHourly} /></div>
        <div class="space-y-1"><label class="text-xs" for="events-per-day-0-unlimited-2">Events per day (0 = unlimited)</label><Input id="events-per-day-0-unlimited-2" type="number" min="0" bind:value={quotaDefaults.defaultDaily} /></div>
        <Button type="submit" disabled={quotaBusy || !quotaDefaultsDirty}>{quotaBusy ? "Saving…" : "Save"}</Button>
      </form>
      </CardUI.Content>
    </CardUI.Root>
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Single sign-on</CardUI.Title>
        <CardUI.Description>
          {#if ssoSettings.enabled}
            {ssoSettings.name} · {ssoSettings.issuer}. {#if ssoSettings.autoProvision === false}Auto-provisioning is off: only pre-created accounts can sign in (see the SSO account form under Users &amp; Teams).{:else}First login auto-provisions a member; matching emails link existing accounts.{/if}
            {#if ssoSettings.groupProjects?.length}Group project grants: {ssoSettings.groupProjects.map((m) => `${m.group} → ${m.projects.join(", ")}`).join("; ")} (synced on every login).{/if}
          {:else}
            Not configured. Set SPLAT_OIDC_ISSUER, SPLAT_OIDC_CLIENT_ID, and SPLAT_OIDC_CLIENT_SECRET, then restart.
          {/if}
        </CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      {#if ssoSettings.enabled}
        <form on:submit={saveSSO} class="flex flex-wrap items-center gap-3">
          <label class="flex items-center gap-2 text-sm"><input type="checkbox" bind:checked={ssoSettings.passwordLoginDisabled} /> Disable password login (SSO-only sign-in)</label>
          <Button type="submit" size="sm" disabled={ssoBusy || !ssoDirty}>{ssoBusy ? "Saving…" : "Save"}</Button>
        </form>
      {:else}
        <p class="text-xs text-muted-foreground">Password login cannot be disabled until a provider is configured — that combination would lock everyone out.</p>
      {/if}
      </CardUI.Content>
    </CardUI.Root>
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Trace correlation</CardUI.Title>
        <CardUI.Description>URL template with &#123;trace_id&#125; placeholder, e.g. https://tempo.example.com/explore?traceID=&#123;trace_id&#125;</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <form on:submit={saveTracing} class="flex items-center gap-2">
        <div class="min-w-0 flex-1"><Input bind:value={traceURL} aria-label="Trace URL template" placeholder="https://…/&#123;trace_id&#125;" /></div>
        <Button type="submit" size="sm" disabled={traceBusy || !traceDirty}>{traceBusy ? "Saving…" : "Save"}</Button>
      </form>
      </CardUI.Content>
    </CardUI.Root>
    <CardUI.Root class="gap-0 py-4 xl:col-span-2">
      <CardUI.Header>
        <CardUI.Title>Forge issue template</CardUI.Title>
        <CardUI.Description>Defaults applied when Splat files an issue on the linked repository. Projects can override labels (appended), title prefix and description footer (replaced). Bodies carry a backlink and the latest event's exceptions, capped at GitHub's 65,536-character limit.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <form on:submit={saveForge} class="space-y-3">
        <div class="space-y-1"><label class="text-xs" for="forge-labels">Labels (comma or newline separated)</label><textarea id="forge-labels" rows="2" bind:value={forgeLabels} placeholder="bug, triage" class="flex w-full rounded-md border border-input bg-background px-3 py-2 text-sm shadow-sm transition-colors placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"></textarea></div>
        <div class="grid gap-3 md:grid-cols-2">
          <div class="space-y-1"><label class="text-xs" for="title-prefix-3">Title prefix</label><Input id="title-prefix-3" bind:value={forgeForm.titlePrefix} placeholder="[Splat]" /></div>
          <div class="space-y-1"><label class="text-xs" for="description-footer-4">Description footer</label><Input id="description-footer-4" bind:value={forgeForm.footer} placeholder="Filed from Splat" /></div>
        </div>
        <div class="space-y-1"><label class="text-xs" for="forge-assignees">Assignee mapping (one Splat username = GitHub login per line)</label><textarea id="forge-assignees" rows="3" bind:value={forgeAssignees} placeholder={"jane=jane-gh"} class="flex w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs shadow-sm transition-colors placeholder:text-muted-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring"></textarea></div>
        <Button type="submit" size="sm" disabled={forgeBusy || !forgeDirty}>{forgeBusy ? "Saving…" : "Save"}</Button>
      </form>
      </CardUI.Content>
    </CardUI.Root>
    </div>

        {:else if tab === "mcp"}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title class="flex items-center gap-2"><Bot class="size-4" /> Model Context Protocol</CardUI.Title>
        <CardUI.Description>
          Let AI assistants query and triage Splat directly at <code class="font-mono">{mcp.endpoint}</code>.
          Disabled by default — while off, the endpoint returns 404 and no credential is accepted.
        </CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
        <div class="flex flex-wrap items-center gap-3">
          <label class="flex items-center gap-2 text-sm"><input type="checkbox" bind:checked={mcp.enabled} disabled={mcpBusy} on:change={toggleMCP} /> Enable the MCP endpoint</label>
        </div>
        <p class="mt-2 text-xs text-muted-foreground">Each signed-in user approves and disconnects their own assistants on the Assistants page. Secrets are shown once and stored only as hashes.</p>
        <Button size="sm" variant="outline" class="mt-3" on:click={() => navigate("/assistants")}>Open Assistants</Button>
      </CardUI.Content>
    </CardUI.Root>
        {:else if tab === "notifications"}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header class="flex-row items-start justify-between gap-2">
        <div>
          <CardUI.Title>Integrations</CardUI.Title>
          <CardUI.Description>Named destinations. Create e.g. one Telegram integration per project/channel, then link them in alert rules.</CardUI.Description>
        </div>
        <Button size="sm" variant="outline" class="shrink-0" on:click={newIntegration}>New integration</Button>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        {#if integrations.length === 0}
          <p class="text-xs text-muted-foreground">No integrations yet — create one to start alerting.</p>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each integrations as i}
              <div class="flex flex-wrap items-center justify-between gap-2 p-2 text-xs">
                <span>
                  <span class="font-medium">{i.name || "(unnamed)"}</span>
                  <span class="text-muted-foreground"> · {i.provider}</span>
                  {#if i.enabled}<span class="text-green-700 dark:text-green-400"> · enabled</span>{:else}<span class="text-muted-foreground"> · disabled</span>{/if}
                  {#if i.failureCount > 0}<span class="text-destructive"> · {i.failureCount} failures</span>{/if}
                  <span class="block font-mono text-muted-foreground">{credSummary(i)}</span>
                </span>
                <span class="flex gap-2">
                  <Button size="sm" variant="outline" on:click={() => editIntegration(i)}>Edit</Button>
                  <Button size="sm" variant="outline" on:click={() => testIntegration(i.id)}>Send test</Button>
                  <Button size="sm" variant="outline" on:click={() => deleteIntegration(i.id)}>Delete</Button>
                </span>
              </div>
            {/each}
          </div>
        {/if}
        {#if editingIntegration}
          <Dialog open={true} title={editingIntegration.id ? "Edit integration" : "New integration"} onClose={() => (editingIntegration = null)}>
            <form on:submit={saveIntegration} class="space-y-3">
              <div class="grid grid-cols-2 gap-3">
                <div class="space-y-1"><label class="text-xs" for="name-5">Name</label><Input id="name-5" bind:value={editingIntegration.name} placeholder="Team A Telegram" /></div>
                <div class="space-y-1"><label class="text-xs" for="integration-provider">Provider</label>
                  <select id="integration-provider" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={editingIntegration.provider}>
                    {#each providers as pv}<option value={pv}>{pv}</option>{/each}
                  </select>
                </div>
              </div>
              {#if editingIntegration.provider === "telegram"}
                <div class="space-y-1"><label class="text-xs" for="bot-token-blank-keeps-stored-6">Bot token (blank keeps stored)</label><Input id="bot-token-blank-keeps-stored-6" type="password" bind:value={editingIntegration.creds.bot_token} placeholder="leave blank to keep" /></div>
                <div class="space-y-1"><label class="text-xs" for="default-chat-id-7">Default chat ID</label><Input id="default-chat-id-7" bind:value={editingIntegration.creds.default_chat_id} placeholder="-100123…" /></div>
              {:else if editingIntegration.provider === "smtp"}
                <div class="grid grid-cols-2 gap-3">
                  <div class="space-y-1"><label class="text-xs" for="host-8">Host</label><Input id="host-8" bind:value={editingIntegration.creds.host} placeholder="smtp.example.com" /></div>
                  <div class="space-y-1"><label class="text-xs" for="port-9">Port</label><Input id="port-9" type="number" bind:value={editingIntegration.creds.port} /></div>
                  <div class="space-y-1"><label class="text-xs" for="username-10">Username</label><Input id="username-10" bind:value={editingIntegration.creds.username} /></div>
                  <div class="space-y-1"><label class="text-xs" for="password-blank-keeps-11">Password (blank keeps)</label><Input id="password-blank-keeps-11" type="password" bind:value={editingIntegration.creds.password} placeholder="leave blank to keep" /></div>
                  <div class="space-y-1"><label class="text-xs" for="from-address-12">From address</label><Input id="from-address-12" bind:value={editingIntegration.creds.from} placeholder="splat@example.com" /></div>
                </div>
              {:else if editingIntegration.provider === "generic"}
                <div class="space-y-1"><label class="text-xs" for="url-13">URL</label><Input id="url-13" bind:value={editingIntegration.creds.url} placeholder="https://ops.example.com/hook" /></div>
                <div class="space-y-1"><label class="text-xs" for="secret-blank-keeps-unsigned-14">Secret (blank keeps/unsigned)</label><Input id="secret-blank-keeps-unsigned-14" type="password" bind:value={editingIntegration.creds.secret} placeholder="leave blank to keep" /></div>
                <div class="space-y-1"><label class="text-xs" for="body-template-14">Body template (optional)</label><textarea id="body-template-14" class="min-h-[96px] w-full rounded-md border border-input bg-background px-3 py-2 font-mono text-xs" bind:value={editingIntegration.creds.body_template} placeholder={'{"project":"{{.project}}","message":"{{.message}}"}'}></textarea></div>
                <p class="text-xs text-muted-foreground">Go template over alert fields (project, environment, kind, exception_type, message, event_count, issue_url, timestamp, is_new, reopened, level). Leave blank for the default JSON payload. Custom headers can be set per rule via extra_headers.</p>
              {:else}
                <div class="space-y-1"><label class="text-xs" for="webhook-url-15">Webhook URL</label><Input id="webhook-url-15" bind:value={editingIntegration.creds.url} placeholder="https://…" /></div>
              {/if}
              <label class="flex items-center gap-2 text-sm"><input type="checkbox" bind:checked={editingIntegration.enabled} /> Enabled</label>
              <div class="flex gap-2">
                <Button type="submit" size="sm" disabled={integrationBusy || !integrationDirty}>{integrationBusy ? "Saving…" : "Save integration"}</Button>
                <Button size="sm" variant="outline" on:click={() => (editingIntegration = null)}>Cancel</Button>
              </div>
            </form>
          </Dialog>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if tab === "rules"}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header class="flex-row items-start justify-between gap-2">
        <div>
          <CardUI.Title>Alert rules</CardUI.Title>
          <CardUI.Description>Rules decide which events alert and where. Link one or more integrations per rule; each link can override the destination.</CardUI.Description>
        </div>
        <Button size="sm" variant="outline" class="shrink-0" on:click={newRule}>New rule</Button>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        {#if rules.length === 0}
          <p class="text-xs text-muted-foreground">No rules yet — nothing will alert.</p>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each rules as r}
              <div class="flex flex-wrap items-center justify-between gap-2 p-2 text-xs">
                <span>
                  <span class="font-medium">{r.name || "(unnamed rule)"}</span>
                  <span class="text-muted-foreground"> · {projectName(r.projectId)}{r.environment ? ` · ${r.environment}` : ""} · cooldown {r.cooldownSeconds}s</span>
                  <span class="block text-muted-foreground">
                    {#if r.notifyNewIssue}new{/if}{#if r.notifyReopened}{r.notifyNewIssue ? " · " : ""}reopened{/if}{#if r.notifyNewEvent} · every event{/if}{#if r.notifyThreshold > 0} · ≥{r.notifyThreshold} events{/if}
                    · → {(r.integrations?.length ? r.integrations.map(ruleLinkLabel) : ["no destinations"]).join(", ")}
                  </span>
                </span>
                <span class="flex gap-2">
                  <Button size="sm" variant="outline" on:click={() => editRule(r)}>Edit</Button>
                  <Button size="sm" variant="outline" on:click={() => deleteRule(r.id)}>Delete</Button>
                </span>
              </div>
            {/each}
          </div>
        {/if}
        {#if editingRule}
          <Dialog open={true} title={editingRule.id ? "Edit alert rule" : "New alert rule"} onClose={() => (editingRule = null)}>
            <form on:submit={saveRule} class="space-y-3">
              <div class="grid grid-cols-2 gap-3">
                <div class="space-y-1"><label class="text-xs" for="name-16">Name</label><Input id="name-16" bind:value={editingRule.name} placeholder="Production → Team A" /></div>
                <div class="space-y-1"><label class="text-xs" for="rule-project">Project</label>
                  <select id="rule-project" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={editingRule.projectId}>
                    <option value={null}>All projects</option>
                    {#each projects as p}<option value={p.id}>{p.name}</option>{/each}
                  </select>
                </div>
                <div class="space-y-1"><label class="text-xs" for="environment-blank-all-17">Environment (blank = all)</label><Input id="environment-blank-all-17" bind:value={editingRule.environment} placeholder="production" /></div>
                <div class="space-y-1"><label class="text-xs" for="cooldown-seconds-18">Cooldown (seconds)</label><Input id="cooldown-seconds-18" type="number" bind:value={editingRule.cooldownSeconds} /></div>
                <div class="space-y-1"><label class="text-xs" for="alert-at-event-count-0-off-19">Alert at event count (0 = off)</label><Input id="alert-at-event-count-0-off-19" type="number" bind:value={editingRule.notifyThreshold} /></div>
              </div>
              <div class="flex gap-4 text-sm">
                <label class="flex items-center gap-2"><input type="checkbox" bind:checked={editingRule.notifyNewIssue} /> New issues</label>
                <label class="flex items-center gap-2"><input type="checkbox" bind:checked={editingRule.notifyReopened} /> Reopened</label>
                <label class="flex items-center gap-2"><input type="checkbox" bind:checked={editingRule.notifyNewEvent} /> Every new event</label>
              </div>
              <div class="space-y-2">
                <p class="text-xs">Integrations</p>
                {#if integrations.length === 0}
                  <p class="text-xs text-muted-foreground">No integrations yet — create one under Notifications first.</p>
                {:else}
                  <div class="space-y-2">
                    {#each integrations as i}
                      <div class="rounded-md border border-border p-2">
                        <label class="flex items-center gap-2 text-sm">
                          <input type="checkbox" checked={(editingRule.integrations ?? []).some((l) => l.integrationId === i.id)} on:change={() => toggleRuleIntegration(i.id)} />
                          <span class="font-medium">{i.name}</span><span class="text-muted-foreground">· {i.provider}{i.enabled ? "" : " (disabled)"}</span>
                        </label>
                        {#if (editingRule.integrations ?? []).some((l) => l.integrationId === i.id)}
                          <div class="mt-2 grid grid-cols-2 gap-2">
                            {#if i.provider === "telegram"}
                              <div class="space-y-1"><label class="text-xs" for={`rule-chat-${i.id}`}>Chat ID override (blank = default)</label><Input id={`rule-chat-${i.id}`} value={getOverride(i.id, "chat_id")} on:input={(e) => setOverride(i.id, "chat_id", (e.target as HTMLInputElement).value)} placeholder={String((i.credentials?.default_chat_id ?? "") || "default")} /></div>
                            {:else if i.provider === "smtp"}
                              <div class="space-y-1 col-span-2"><label class="text-xs" for={`rule-recipients-${i.id}`}>Recipients (comma-separated)</label><Input id={`rule-recipients-${i.id}`} value={toString(i.id)} on:input={(e) => setToString(i.id, (e.target as HTMLInputElement).value)} placeholder="ops@example.com" /></div>
                            {:else if i.provider === "generic"}
                              <div class="space-y-1"><label class="text-xs" for={`rule-url-${i.id}`}>URL override (blank = default)</label><Input id={`rule-url-${i.id}`} value={getOverride(i.id, "url")} on:input={(e) => setOverride(i.id, "url", (e.target as HTMLInputElement).value)} placeholder="default" /></div>
                            {:else}
                              <div class="space-y-1"><label class="text-xs" for={`rule-url-${i.id}`}>URL override (blank = default)</label><Input id={`rule-url-${i.id}`} value={getOverride(i.id, "url")} on:input={(e) => setOverride(i.id, "url", (e.target as HTMLInputElement).value)} placeholder="default" /></div>
                            {/if}
                          </div>
                        {/if}
                      </div>
                    {/each}
                  </div>
                {/if}
              </div>
              <div class="flex gap-2">
                <Button type="submit" size="sm" disabled={ruleBusy || !ruleDirty}>{ruleBusy ? "Saving…" : "Save rule"}</Button>
                <Button size="sm" variant="outline" on:click={() => (editingRule = null)}>Cancel</Button>
              </div>
            </form>
          </Dialog>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if tab === "keys"}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>API keys</CardUI.Title>
        <CardUI.Description>Bearer tokens for automation: <span class="font-mono">ingest</span> posts events without a DSN, <span class="font-mono">read</span>/<span class="font-mono">write</span> use the management API without a session, <span class="font-mono">releases</span> opens the release automation route. <span class="font-mono">tokens:create</span> mints children that can never exceed the creator; created-by is shown below. Optionally bound to one project and with an expiry. Secrets are shown once — only hashes are stored.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        {#if freshSecret}
          <div class="space-y-2 rounded-md border border-border bg-muted p-3">
            <p class="text-xs font-medium">Copy this secret now — it will never be shown again:</p>
            <code class="block overflow-x-auto font-mono text-xs">{freshSecret}</code>
            <div class="flex gap-2">
              <Button size="sm" variant="outline" on:click={copySecret}>Copy</Button>
              <Button size="sm" variant="outline" on:click={() => (freshSecret = "")}>Done</Button>
            </div>
          </div>
        {/if}
        {#if keys.length === 0}
          <p class="text-xs text-muted-foreground">No API keys yet.</p>
        {:else}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each keys as k}
              <div class="flex flex-wrap items-center justify-between gap-2 p-2 text-xs">
                <span>
                  <span class="font-medium">{k.name || "(unnamed)"}</span>
                  {#if k.revoked}<span class="text-destructive"> · revoked</span>{/if}
                  <span class="block font-mono text-muted-foreground">{k.prefix}… · {k.scopes.join(", ")}{k.pluginPermissions.length ? ` · permissions: ${k.pluginPermissions.join(", ")}` : ""} · {k.projectId === null ? "all projects" : projectName(k.projectId)}{k.createdBy ? ` · created by ${k.createdByName || k.createdByPrefix || `#${k.createdBy}`}` : ""}{k.expiresAt ? ` · expires ${k.expiresAt}` : ""}{k.lastUsedAt ? ` · used ${k.lastUsedAt}` : " · never used"}</span>
                </span>
                <span class="flex gap-2">
                  {#if !k.revoked}
                    <Button size="sm" variant="outline" on:click={() => rotateKey(k.id)}>Rotate</Button>
                    <Button size="sm" variant="outline" on:click={() => revokeKey(k.id)}>Revoke</Button>
                  {/if}
                  <Button size="sm" variant="outline" on:click={() => deleteKey(k.id)}>Delete</Button>
                </span>
              </div>
            {/each}
          </div>
        {/if}
        <Button size="sm" variant="outline" on:click={() => (showNewKey = true)}>New key</Button>
        {#if showNewKey}
          <Dialog open={true} title="New API key" onClose={() => (showNewKey = false)}>
            <form on:submit={createKey} class="space-y-3">
              <div class="grid grid-cols-2 gap-3">
                <div class="space-y-1"><label class="text-xs" for="name-20">Name</label><Input id="name-20" bind:value={newKey.name} placeholder="CI deploy key" /></div>
                <div class="space-y-1"><label class="text-xs" for="key-project">Project</label>
                  <select id="key-project" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={newKey.projectId}>
                    <option value={null}>All projects</option>
                    {#each projects as p}<option value={p.id}>{p.name}</option>{/each}
                  </select>
                </div>
                <div class="space-y-1"><label class="text-xs" for="expires-optional-yyyy-mm-dd-21">Expires (optional, YYYY-MM-DD)</label><Input id="expires-optional-yyyy-mm-dd-21" bind:value={newKey.expiresAt} placeholder="" /></div>
                <div class="space-y-1"><label class="text-xs" for="key-plugin-permissions">Plugin permissions (comma-separated, optional)</label><Input id="key-plugin-permissions" bind:value={newKey.pluginPermissions} placeholder="releases, alerts" /></div>
              </div>
              <div class="space-y-1">
                <p class="text-xs">Scopes</p>
                <div class="flex flex-wrap gap-3 text-sm">
                  {#each allScopes as s}
                    <label class="flex items-center gap-1.5"><input type="checkbox" checked={newKey.scopes.includes(s)} on:change={() => toggleScope(s)} /> {s}</label>
                  {/each}
                </div>
              </div>
              <div class="flex gap-2">
                <Button type="submit" size="sm" disabled={keyBusy}>{keyBusy ? "Creating…" : "Create key"}</Button>
                <Button size="sm" variant="outline" on:click={() => (showNewKey = false)}>Cancel</Button>
              </div>
            </form>
          </Dialog>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if tab === "users"}
    <div class="space-y-4">
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Invite to the team</CardUI.Title>
        <CardUI.Description>No email is sent by default — the invite link is copied to your clipboard, share it yourself. SMTP integrations also trigger an email when configured. Links expire after 48 hours.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <form on:submit={createInvite} class="flex flex-col gap-3 sm:flex-row sm:items-end">
        <div class="flex-1 space-y-1"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="email-22">Email</label><Input id="email-22" type="email" required bind:value={inviteForm.email} placeholder="name@company.com" autocomplete="email" /></div>
        <div class="flex-1 space-y-1"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="username-23">Username</label><Input id="username-23" required bind:value={inviteForm.username} placeholder="jane" autocomplete="username" /></div>
        <div class="space-y-1 sm:w-36"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="invite-role">Role</label>
          <select id="invite-role" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={inviteForm.role}>
            <option value="member">member</option>
            <option value="viewer">viewer</option>
            <option value="admin">admin</option>
          </select>
        </div>
        <Button type="submit" disabled={inviteBusy}><UserPlus class="size-4" /> {inviteBusy ? "Inviting…" : "Invite"}</Button>
      </form>
      {#if inviteLink}
        <p class="mt-3 rounded-md bg-muted px-2 py-1.5 font-mono text-xs break-all">Share this link: {inviteLink}</p>
      {/if}
      </CardUI.Content>
    </CardUI.Root>
    {#if ssoSettings.enabled}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Create SSO account</CardUI.Title>
        <CardUI.Description>Pre-create a passwordless account for someone who will sign in through {ssoSettings.name} — with their role already set. Give the exact SSO subject to link one identity up front; without it, their first login links by verified email. With auto-provisioning off, only accounts created here (or otherwise pre-created) can sign in.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <form on:submit={createSSOUser} class="flex flex-col gap-3 sm:flex-row sm:flex-wrap sm:items-end">
        <div class="flex-1 space-y-1"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="sso-email">Email</label><Input id="sso-email" type="email" required bind:value={newSSOUser.email} placeholder="name@company.com" autocomplete="email" /></div>
        <div class="flex-1 space-y-1"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="sso-username">Username</label><Input id="sso-username" required bind:value={newSSOUser.username} placeholder="jane" autocomplete="off" /></div>
        <div class="space-y-1 sm:w-36"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="sso-role">Role</label>
          <select id="sso-role" class="h-9 w-full rounded-md border border-input bg-background px-2 text-sm" bind:value={newSSOUser.role}>
            <option value="member">member</option>
            <option value="viewer">viewer</option>
            <option value="admin">admin</option>
          </select>
        </div>
        <div class="flex-1 space-y-1"><label class="text-xs font-bold uppercase tracking-widest text-muted-foreground" for="sso-subject">Subject (optional)</label><Input id="sso-subject" bind:value={newSSOUser.subject} placeholder="exact sub claim" autocomplete="off" /></div>
        <Button type="submit" disabled={ssoUserBusy}><UserPlus class="size-4" /> {ssoUserBusy ? "Creating…" : "Create SSO account"}</Button>
      </form>
      </CardUI.Content>
    </CardUI.Root>
    {/if}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Team members</CardUI.Title>
        <CardUI.Description>Admins bypass every check. Members only see projects granted to them directly or through a team. The first account (primary) cannot be demoted or removed.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      {#if users.length}
        <div class="hidden max-h-80 overflow-auto rounded-md border border-border md:block">
          <table class="w-full min-w-[34rem] text-sm">
            <thead><tr class="sticky top-0 z-10 border-b border-border bg-card text-left text-xs text-muted-foreground">
              <th scope="col" class="px-2 py-2">User</th><th scope="col" class="px-2 py-2">Role</th><th scope="col" class="px-2 py-2">Status</th><th scope="col" class="px-2 py-2">Last login</th><th scope="col" class="px-2 py-2">Change role</th><th scope="col" class="px-2 py-2 text-right">Actions</th>
            </tr></thead>
            <tbody class="divide-y divide-border">
              {#each users as u}
                <tr>
                  <td class="max-w-64 px-2 py-2"><span class="font-medium">{u.username}</span>{#if u.username === meUsername}<span class="text-muted-foreground"> (you)</span>{/if}<br /><span class="font-mono text-xs break-all text-muted-foreground">{u.email || "—"}</span>
                    {#if u.totpEnabled}<span class="ml-1 rounded-md bg-green-600/15 px-1.5 py-0.5 text-[11px] font-medium text-green-700 dark:text-green-400">2FA</span>{/if}
                    {#if u.passkeyCount > 0}<span class="ml-1 rounded-md bg-violet-600/15 px-1.5 py-0.5 text-[11px] font-medium text-violet-700 dark:text-violet-400">Passkey{u.passwordless ? " only" : ""}</span>{/if}
                    {#if u.sso}<span class="ml-1 rounded-md bg-blue-600/15 px-1.5 py-0.5 text-[11px] font-medium text-blue-700 dark:text-blue-400">SSO</span>{/if}
                  </td>
                  <td class="px-2 py-2"><span class={`rounded-md px-2 py-0.5 text-xs font-medium ${roleBadge(u.role)}`}>{u.role}</span></td>
                  <td class="px-2 py-2 text-xs whitespace-nowrap text-muted-foreground">active</td>
                  <td class="px-2 py-2 text-xs whitespace-nowrap text-muted-foreground">{u.lastLogin ? formatRelative(u.lastLogin, $now) : "never"}</td>
                  <td class="px-2 py-2">
                    {#if isLocked(u)}
                      <span class="inline-flex items-center gap-1.5 text-xs whitespace-nowrap text-muted-foreground" title={lockedRoleTitle(u)}><Lock class="size-3.5 shrink-0" />{lockedRoleLabel(u)}</span>
                    {:else}
                      <select class="h-8 rounded-md border border-input bg-background px-2 text-xs" value={u.role} on:change={(e) => setRole(u, (e.target as HTMLSelectElement).value)} aria-label={`Change role for ${u.username}`}>
                        <option value="member">member</option>
                        <option value="viewer">viewer</option>
                        <option value="admin">admin</option>
                      </select>
                    {/if}
                  </td>
                  <td class="px-2 py-2 text-right">
                    <span class="inline-flex gap-1 whitespace-nowrap">
                      <Button size="sm" variant="outline" on:click={() => (resetPw = { id: u.id, username: u.username, password: "" })}>Reset password</Button>
                      {#if u.totpEnabled}<Button size="sm" variant="outline" on:click={() => resetUser2fa(u.id, u.username)}>Reset 2FA</Button>{/if}
                      {#if u.passkeyCount > 0}<Button size="sm" variant="outline" on:click={() => resetUserPasskeys(u.id, u.username)} aria-label={`Reset passkeys for ${u.username}`}><Fingerprint class="size-3.5" /> Reset passkeys</Button>{/if}
                      {#if !isLocked(u)}<Button size="sm" variant="outline" aria-label={`Delete user ${u.username}`} on:click={() => confirmDeleteMember(u)}><Trash2 class="size-3.5" /></Button>{/if}
                    </span>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
        <div class="space-y-3 md:hidden">
          {#each users as u}
            <div class="rounded-lg border p-3 space-y-2">
              <div class="flex items-start justify-between gap-2">
                <div class="min-w-0"><p class="truncate text-sm font-medium">{u.username}{#if u.username === meUsername}<span class="text-muted-foreground"> (you)</span>{/if}</p>
                <p class="truncate font-mono text-xs text-muted-foreground">{u.email || "—"}</p>
                <p class="text-xs text-muted-foreground">{u.lastLogin ? `last login ${formatRelative(u.lastLogin, $now)}` : "never logged in"}</p>
                {#if u.passkeyCount > 0}<button class="text-left text-[11px] font-medium text-violet-700 hover:underline dark:text-violet-400" on:click={() => resetUserPasskeys(u.id, u.username)}>Passkey{u.passwordless ? " only" : ""} · reset</button>{/if}</div>
                <span class={`shrink-0 rounded-md px-2 py-0.5 text-xs font-medium ${roleBadge(u.role)}`}>{u.role}</span>
              </div>
              <div class="flex flex-wrap items-center gap-2">
                {#if isLocked(u)}
                  <span class="inline-flex h-8 min-w-0 flex-1 items-center gap-1.5 text-xs text-muted-foreground" title={lockedRoleTitle(u)}><Lock class="size-3.5 shrink-0" />{lockedRoleLabel(u)}</span>
                {:else}
                  <select aria-label={`Role for ${u.username}`} class="h-8 min-w-0 flex-1 rounded-md border border-input bg-background px-2 text-xs" value={u.role} on:change={(e) => setRole(u, (e.target as HTMLSelectElement).value)}>
                    <option value="member">member</option>
                    <option value="viewer">viewer</option>
                    <option value="admin">admin</option>
                  </select>
                {/if}
                <Button size="sm" variant="outline" on:click={() => (resetPw = { id: u.id, username: u.username, password: "" })}>Reset password</Button>
                {#if u.totpEnabled}<Button size="sm" variant="outline" on:click={() => resetUser2fa(u.id, u.username)}>Reset 2FA</Button>{/if}
                {#if !isLocked(u)}<Button size="sm" variant="outline" aria-label={`Delete user ${u.username}`} on:click={() => confirmDeleteMember(u)}><Trash2 class="size-4" /></Button>{/if}
              </div>
            </div>
          {/each}
        </div>
      {:else}
        <p class="text-xs text-muted-foreground">No users yet.</p>
      {/if}
      </CardUI.Content>
    </CardUI.Root>
    <div class="grid gap-4 xl:grid-cols-2">
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Pending invitations</CardUI.Title>
        <CardUI.Description>Links expire after 48 hours and work once. An invite link is shown only when the invite is created and cannot be recovered later — revoke and re-create it if lost.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      {#if invitations.filter((i) => i.status === "pending").length === 0}
        <div class="flex items-center gap-3"><Mail class="size-5 shrink-0 text-muted-foreground" /><p class="text-sm text-muted-foreground">No pending invites. New invites appear here for revoke.</p></div>
      {:else}
        <ul class="max-h-64 space-y-2 overflow-y-auto pr-1">
          {#each invitations.filter((i) => i.status === "pending") as inv}
            <li class="flex items-center justify-between gap-3 rounded-lg border p-3">
              <div class="min-w-0"><p class="truncate text-sm font-medium">{inv.email} <span class="font-mono text-xs text-muted-foreground">({inv.username})</span></p>
              <p class="text-xs text-muted-foreground">expires {formatRelative(inv.expiresAt, $now)} · <span class={`rounded px-1.5 py-0.5 text-[11px] font-medium ${roleBadge(inv.role)}`}>{inv.role}</span></p></div>
              <span class="flex shrink-0 gap-1">
                <Button size="sm" variant="outline" on:click={() => revokeInvite(inv.token, inv.email)} aria-label={`Revoke invite for ${inv.email}`}><X class="size-4" /></Button>
              </span>
            </li>
          {/each}
        </ul>
      {/if}
      </CardUI.Content>
    </CardUI.Root>
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header class="flex-row items-start justify-between gap-2">
        <div>
          <CardUI.Title>Teams</CardUI.Title>
          <CardUI.Description>Group users, then grant whole teams to projects. A member sees a project with a direct grant or any team grant.</CardUI.Description>
        </div>
        <Button size="sm" variant="outline" class="shrink-0" on:click={() => (showNewTeam = true)}>New team</Button>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-4">
        {#if teams.length}
          <div class="max-h-96 space-y-3 overflow-y-auto pr-1">
            {#each teams as t}
              <div class="rounded-md border border-border p-3">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <p class="text-sm font-medium">{t.name} <span class="font-mono text-xs text-muted-foreground">{t.slug}</span></p>
                  <Button size="sm" variant="outline" on:click={() => deleteTeam(t.id, t.name)}>Delete</Button>
                </div>
                <div class="mt-2">
                  <p class="text-xs text-muted-foreground">Members ({t.memberIds.length})</p>
                  <div class="mt-1 flex flex-wrap gap-1">
                    {#each t.memberIds as uid}
                      <span class="inline-flex items-center gap-1 rounded-md bg-muted px-2 py-0.5 text-xs">
                        {usernameOf(uid)}
                        <button class="text-muted-foreground hover:text-foreground" aria-label="Remove {usernameOf(uid)}" on:click={() => removeTeamMember(t.id, t.name, uid)}>✕</button>
                      </span>
                    {:else}
                      <span class="text-xs text-muted-foreground">No members yet.</span>
                    {/each}
                  </div>
                  <div class="mt-2 flex gap-2">
                    <select class="h-8 min-w-0 flex-1 rounded-md border border-input bg-background px-2 text-xs" bind:value={teamAddUser[t.id]}>
                      <option value={null}>Add member…</option>
                      {#each users.filter((u) => !t.memberIds.includes(u.id)) as u}<option value={u.id}>{u.username}</option>{/each}
                    </select>
                    <Button size="sm" variant="outline" disabled={!teamAddUser[t.id] || teamMemberBusy[t.id]} on:click={() => addTeamMember(t.id)}>{teamMemberBusy[t.id] ? "Adding…" : "Add"}</Button>
                  </div>
                </div>
                <div class="mt-2">
                  <p class="text-xs text-muted-foreground">Projects ({t.projectIds.length})</p>
                  <div class="mt-1 flex flex-wrap gap-1">
                    {#each t.projectIds as pid}
                      <span class="inline-flex items-center gap-1 rounded-md bg-muted px-2 py-0.5 text-xs">
                        {projectName(pid)}
                        <button class="text-muted-foreground hover:text-foreground" aria-label="Revoke {projectName(pid)}" on:click={() => revokeTeamProject(t.id, t.name, pid)}>✕</button>
                      </span>
                    {:else}
                      <span class="text-xs text-muted-foreground">No project grants yet.</span>
                    {/each}
                  </div>
                  <div class="mt-2 flex gap-2">
                    <select class="h-8 min-w-0 flex-1 rounded-md border border-input bg-background px-2 text-xs" bind:value={teamAddProject[t.id]}>
                      <option value={null}>Grant project…</option>
                      {#each projects.filter((p) => !t.projectIds.includes(p.id)) as p}<option value={p.id}>{p.name}</option>{/each}
                    </select>
                    <Button size="sm" variant="outline" disabled={!teamAddProject[t.id] || teamProjectBusy[t.id]} on:click={() => grantTeamProject(t.id)}>{teamProjectBusy[t.id] ? "Granting…" : "Grant"}</Button>
                  </div>
                </div>
              </div>
            {/each}
          </div>
        {:else}
          <p class="text-xs text-muted-foreground">No teams yet.</p>
        {/if}
        {#if showNewTeam}
          <Dialog open={true} title="New team" onClose={() => (showNewTeam = false)}>
            <form on:submit={createTeam} class="space-y-3">
              <div class="grid grid-cols-2 gap-3">
                <div class="space-y-1"><label class="text-xs" for="name-24">Name</label><Input id="name-24" bind:value={newTeam.name} placeholder="Backend" autocomplete="off" /></div>
                <div class="space-y-1"><label class="text-xs" for="slug-optional-25">Slug (optional)</label><Input id="slug-optional-25" bind:value={newTeam.slug} placeholder="backend" autocomplete="off" /></div>
              </div>
              <div class="flex gap-2">
                <Button type="submit" size="sm" disabled={teamBusy}>{teamBusy ? "Creating…" : "Create team"}</Button>
                <Button size="sm" variant="outline" on:click={() => (showNewTeam = false)}>Cancel</Button>
              </div>
            </form>
          </Dialog>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
    </div>
    {#if resetPw}
      <Dialog open={true} title={`Reset password for ${resetPw.username}`} onClose={() => (resetPw = null)}>
        <form on:submit={saveResetPassword} class="space-y-3">
          <div class="space-y-1"><label class="text-xs" for="new-password-min-8-chars-26">New password (min 8 chars)</label><Input id="new-password-min-8-chars-26" type="password" bind:value={resetPw.password} autocomplete="new-password" /></div>
          <div class="flex gap-2">
            <Button type="submit" size="sm" disabled={resetPwBusy || resetPw.password.length < 8}>{resetPwBusy ? "Saving…" : "Save password"}</Button>
            <Button size="sm" variant="outline" on:click={() => (resetPw = null)}>Cancel</Button>
          </div>
        </form>
      </Dialog>
    {/if}
    {#if memberToDelete}
      <ConfirmDialog open={true} title={`Remove “${memberToDelete.username}”?`} description="Their sessions end immediately and their grants disappear." confirmLabel="Remove" busy={false} onConfirm={runDeleteMember} onCancel={() => (memberToDelete = null)} />
    {/if}
    </div>
{:else if tab === "audit"}
    <CardUI.Root class="gap-0 py-4">
      <CardUI.Header>
        <CardUI.Title>Audit log</CardUI.Title>
        <CardUI.Description>Authentication and management actions, newest first. Append-only — entries are never edited or swept.</CardUI.Description>
      </CardUI.Header>
      <CardUI.Content>
      <div class="space-y-3">
        <form class="flex gap-2" on:submit={(e) => { e.preventDefault(); auditOffset = 0; loadAudit(); }}>
          <Input bind:value={auditFilter} aria-label="Filter audit log by action" placeholder="Filter by action prefix, e.g. auth. or users." />
          <Button type="submit" size="sm" variant="outline">Filter</Button>
          <Button size="sm" variant="outline" on:click={loadAudit}>Refresh</Button>
        </form>
        {#if auditEntries.length}
          <div class="divide-y divide-border rounded-md border border-border">
            {#each auditEntries as e}
              <div class="space-y-0.5 p-2 text-xs">
                <p>
                  <span class="font-mono font-medium">{e.action}</span>
                  <span class="text-muted-foreground"> · {e.actorUsername || "(anonymous)"}{e.entityType ? ` · ${e.entityType}${e.entityId ? " " + e.entityId : ""}` : ""}</span>
                </p>
                <p class="font-mono text-[11px] text-muted-foreground">{e.createdAt}{e.ip ? ` · ${e.ip}` : ""}{e.detail && e.detail !== "{}" ? ` · ${e.detail}` : ""}</p>
              </div>
            {/each}
          </div>
          <div class="flex items-center justify-between text-xs text-muted-foreground">
            <span>{auditTotal === 0 ? "No entries" : `${auditOffset + 1}–${Math.min(auditOffset + auditPageSize, auditTotal)} of ${auditTotal}`}</span>
            <span class="flex gap-2">
              <Button size="sm" variant="outline" disabled={auditOffset === 0 || auditBusy} on:click={() => auditPage(-1)}>Newer</Button>
              <Button size="sm" variant="outline" disabled={auditOffset + auditPageSize >= auditTotal || auditBusy} on:click={() => auditPage(1)}>Older</Button>
            </span>
          </div>
        {:else}
          <p class="text-xs text-muted-foreground">{auditBusy ? "Loading…" : "No entries yet."}</p>
        {/if}
      </div>
      </CardUI.Content>
    </CardUI.Root>
        {:else if tab === "storage"}
    <div class="min-w-0 space-y-4">
      <div class="flex flex-wrap items-start justify-between gap-4">
        <div>
          <h2 class="text-xl font-semibold tracking-tight">Storage</h2>
          <p class="mt-1 text-sm text-muted-foreground">What is held, how old it is, and which project holds it.</p>
        </div>
        <div class="flex flex-wrap gap-2">
          <Button size="sm" variant="outline" disabled={cleanup?.state === "running" || !storageSummary} on:click={() => (showDeleteData = true)}><Trash2 class="mr-1 size-4" /> Delete data</Button>
          <Button size="sm" disabled={!retention} on:click={() => openRetention()}><Settings2 class="mr-1 size-4" /> Retention</Button>
        </div>
      </div>

      {#if cleanup?.state === "running"}
        <CardUI.Root><CardUI.Content class="flex items-center gap-2 pt-6 text-sm"><Loader2 class="size-4 animate-spin" /> Cleaning… {cleanup.removed ? Object.entries(cleanup.removed).map(([k, v]) => `${k}: ${v}`).join(", ") : "starting"}</CardUI.Content></CardUI.Root>
      {/if}

      {#if !storageSummary}
        <CardUI.Root><CardUI.Content class="space-y-3 pt-6"><Skeleton class="h-3 w-16" /><Skeleton class="h-7 w-28" /><Skeleton class="h-2.5 w-full rounded-full" /></CardUI.Content></CardUI.Root>
      {:else}
        <CardUI.Root><CardUI.Content class="space-y-4 pt-6">
          <div><p class="text-xs font-bold uppercase tracking-widest text-muted-foreground">Total</p>
          <p class="mt-1 text-3xl font-bold">{formatBytes(storageSummary.bytes)}</p></div>
          <div class="flex h-3 w-full gap-0.5 overflow-hidden rounded-full bg-muted" role="img" aria-label={`Storage breakdown: ${storageSummary.events_rows.toLocaleString()} events, ${storageSummary.transactions_rows.toLocaleString()} transactions, ${storageSummary.logs_rows.toLocaleString()} logs, ${storageSummary.source_maps.file_count.toLocaleString()} source maps`}>
            {#each [{ k: "events", v: storageSummary.events_rows, c: "bg-chart-1" }, { k: "transactions", v: storageSummary.transactions_rows, c: "bg-chart-2" }, { k: "logs", v: storageSummary.logs_rows, c: "bg-chart-3" }, { k: "sourceMaps", v: storageSummary.source_maps.file_count, c: "bg-chart-4" }, { k: "metrics", v: storageSummary.metrics_rows ?? 0, c: "bg-chart-5" }] as s}
              {#if s.v > 0}<div class={s.c} style={`width: ${(s.v / Math.max(1, storageSummary.events_rows + storageSummary.transactions_rows + storageSummary.logs_rows + storageSummary.source_maps.file_count + (storageSummary.metrics_rows ?? 0))) * 100}%`}></div>{/if}
            {/each}
          </div>
          <dl class="grid grid-cols-2 gap-4 lg:grid-cols-4">
            <div><dt class="text-sm text-muted-foreground">Events</dt><dd class="text-base font-semibold tabular-nums">{formatBytes(Math.round(storageSummary.bytes * (storageSummary.events_rows / Math.max(1, storageSummary.events_rows + storageSummary.transactions_rows + storageSummary.logs_rows))))}</dd><dd class="text-xs text-muted-foreground">{formatNum(storageSummary.events_rows)} rows</dd></div>
            <div><dt class="text-sm text-muted-foreground">Transactions</dt><dd class="text-base font-semibold tabular-nums">{formatBytes(Math.round(storageSummary.bytes * (storageSummary.transactions_rows / Math.max(1, storageSummary.events_rows + storageSummary.transactions_rows + storageSummary.logs_rows))))}</dd><dd class="text-xs text-muted-foreground">{formatNum(storageSummary.transactions_rows)} rows</dd></div>
            <div><dt class="text-sm text-muted-foreground">Logs</dt><dd class="text-base font-semibold tabular-nums">{formatBytes(Math.round(storageSummary.bytes * (storageSummary.logs_rows / Math.max(1, storageSummary.events_rows + storageSummary.transactions_rows + storageSummary.logs_rows))))}</dd><dd class="text-xs text-muted-foreground">{formatNum(storageSummary.logs_rows)} rows</dd></div>
            <div><dt class="text-sm text-muted-foreground">Metrics</dt><dd class="text-base font-semibold tabular-nums">{formatBytes(Math.round(storageSummary.bytes * (storageSummary.metrics_rows ?? 0) / Math.max(1, storageSummary.events_rows + storageSummary.transactions_rows + storageSummary.logs_rows + (storageSummary.metrics_rows ?? 0))))}</dd><dd class="text-xs text-muted-foreground">{formatNum(storageSummary.metrics_rows ?? 0)} rows</dd></div>
            <div><dt class="text-sm text-muted-foreground">Source maps</dt><dd class="text-base font-semibold tabular-nums">{formatBytes(storageSummary.source_maps.total_bytes)}</dd><dd class="text-xs text-muted-foreground">{storageSummary.source_maps.file_count} files</dd></div>
          </dl>
          <div class="border-t pt-3 text-sm">
            {#if retention && retention.last_run?.status === "running"}<p class="flex items-center gap-2"><Loader2 class="size-3.5 animate-spin" /> Cleaning…</p>
            {:else if retention && retention.next_run_at}<p>Next cleanup {formatRelative(retention.next_run_at, $now)} · frees ~{formatBytes(storageSummary.frees_estimate)}</p>
            {:else}<p class="text-muted-foreground">Retention keeps everything forever — nothing is ever cleaned.</p>{/if}
          </div>
        </CardUI.Content></CardUI.Root>
      {/if}

      <CardUI.Root><CardUI.Header><CardUI.Title class="text-xs font-bold uppercase tracking-widest text-muted-foreground">Age</CardUI.Title><CardUI.Description>Rows per age bucket, per kind. Retention deletes whole buckets past the window.</CardUI.Description></CardUI.Header>
        <CardUI.Content>
          {#if storageAge}
            {@const maxBucketTotal = Math.max(1, ...storageAge.buckets.map((x) => x.events + x.transactions + x.logs))}
            <div class="flex h-24 items-end gap-1 overflow-hidden">
              {#each storageAge.buckets as b, i}
                {@const total = b.events + b.transactions + b.logs}
                <div role="img" aria-label={`Storage bucket ${i}: ${total} rows`} class="flex-1 rounded-sm bg-primary/70" style={`height: ${total > 0 ? Math.min(100, Math.max(4, (total / maxBucketTotal) * 100)) : 2}%`}></div>
              {/each}
            </div>
            <p class="mt-2 text-xs text-muted-foreground">Bounds (days): {storageAge.bounds.join(", ")}</p>
          {:else}<Skeleton class="h-48 w-full" />{/if}
        </CardUI.Content>
      </CardUI.Root>

      <section class="space-y-3">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <h3 class="text-xs font-bold uppercase tracking-widest text-muted-foreground">Projects ({storageProjects.length})</h3>
          {#if storageProjects.length > 8}
            <div class="relative w-64"><Search class="pointer-events-none absolute left-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
            <Input bind:value={storageQuery} aria-label="Search projects" placeholder="Search projects…" class="pl-8" /></div>
          {/if}
        </div>
        <div class="overflow-x-auto rounded-lg border">
          <table class="w-full text-sm">
            <thead><tr class="border-b text-left text-xs text-muted-foreground"><th scope="col" class="px-3 py-2">Project</th><th scope="col" class="px-3 py-2 sm:w-[28%]">Size</th><th scope="col" class="px-3 py-2 text-right">Retention</th></tr></thead>
            <tbody>
              {#each storageProjects.filter((pr) => pr.name.toLowerCase().includes(storageQuery.trim().toLowerCase())) as pr}
                <tr class="border-b last:border-0">
                  <td class="max-w-36 truncate px-3 py-2 font-medium sm:max-w-56">{pr.name}</td>
                  <td class="px-3 py-2"><div class="flex items-center gap-3">
                    <div class="hidden h-1.5 flex-1 overflow-hidden rounded-full bg-muted sm:block"><div class="h-full rounded-full bg-primary" style={`width: ${pr.share * 100}%`}></div></div>
                    <span class="text-right font-medium tabular-nums sm:w-20">{formatBytes(pr.bytes)}</span>
                    <span class="hidden text-xs text-muted-foreground lg:inline">{formatNum(pr.events_count)} ev · {formatNum(pr.transactions_count)} tx · {formatNum(pr.logs_count)} logs</span>
                  </div></td>
                  <td class="px-3 py-2 text-right">
                    <Button size="sm" variant="ghost" on:click={() => openRetention({ id: pr.id, name: pr.name })}>
                      {#if pr.custom}<span class="rounded bg-muted px-2 py-0.5 text-xs">own</span>{:else}<span class="text-muted-foreground">general</span>{/if}
                      <Pencil class="size-3.5 text-muted-foreground" />
                    </Button>
                  </td>
                </tr>
              {:else}
                <tr><td colspan="3" class="px-3 py-8 text-center text-sm text-muted-foreground">No projects yet.</td></tr>
              {/each}
            </tbody>
          </table>
        </div>
      </section>

      <CardUI.Root><CardUI.Header><CardUI.Title>Database maintenance</CardUI.Title><CardUI.Description>Cleanups return freed pages to disk on databases with incremental auto-vacuum. Legacy files need a one-time compaction.</CardUI.Description></CardUI.Header>
        <CardUI.Content><div class="space-y-3">
          <div class="flex flex-wrap gap-2">
            <Button size="sm" variant="outline" disabled={storageBusy !== "" || cleanup?.state === "running"} on:click={runSweep}>{storageBusy === "sweep" ? "Sweeping…" : "Run retention sweep now"}</Button>
            {#if compaction?.needed}
              <Button size="sm" disabled={storageBusy !== "" || cleanup?.state === "running"} on:click={runCompact}>{storageBusy === "compact" ? "Compacting…" : "Compact database"}</Button>
            {/if}
          </div>
          {#if compaction?.needed}
            <p class="text-xs text-muted-foreground">One-time: rewrites the database to enable incremental auto-vacuum. Needs about {formatBytes(compaction.sizeBytes ?? 0)} free disk space{compaction.freeBytes !== undefined ? ` (${formatBytes(compaction.freeBytes)} free now)` : ""}. Current auto-vacuum mode: {compaction.autoVacuum ?? 0} (2 = incremental).</p>
          {:else if compaction}
            <p class="text-xs text-muted-foreground">{compaction.reason ?? "Database already releases freed pages on cleanup."}</p>
          {/if}
        </div></CardUI.Content>
      </CardUI.Root>

      {#if showRetention}
        <Dialog open={true} title={editingProject ? `Retention for ${editingProject.name}` : "Retention settings"} onClose={() => { showRetention = false; editingProject = null; }}>
          <div class="space-y-3">
            {#if retention}
              {#if !editingProject}
                {#each [{ k: "events_days", label: "Events" }, { k: "transactions_days", label: "Transactions" }, { k: "logs_days", label: "Logs" }, { k: "source_maps_days", label: "Source maps (by last use)" }, { k: "check_ins_days", label: "Cron check-ins" }, { k: "metrics_days", label: "Metrics" }] as row (row.k)}
                  {@const key = row.k as keyof typeof retention.settings.defaults}
                  <div class="space-y-1"><label class="text-xs" for={`retention-default-${row.k}`}>{row.label} keep (days, empty = forever)</label>
                  <Input id={`retention-default-${row.k}`} type="number" min="1" placeholder="forever" value={retention.settings.defaults[key] ?? ""} on:input={(e) => setDefaultDays(key, (e.target as HTMLInputElement).value)} /></div>
                {/each}
              {:else}
                {#each [{ k: "events_days", label: "Events" }, { k: "transactions_days", label: "Transactions" }, { k: "logs_days", label: "Logs" }, { k: "source_maps_days", label: "Source maps (by last use)" }, { k: "check_ins_days", label: "Cron check-ins" }, { k: "metrics_days", label: "Metrics" }] as row (row.k)}
                  {@const key = row.k as keyof typeof projectRetention}
                  <div class="space-y-1"><label class="text-xs" for={`retention-project-${row.k}`}>{row.label} keep (days, empty = forever)</label>
                  <Input id={`retention-project-${row.k}`} type="number" min="1" placeholder="inherit" value={projectRetention[key] ?? ""} on:input={(e) => setProjectDays(key, (e.target as HTMLInputElement).value)} /></div>
                {/each}
              {/if}
              {#if retentionPreview}<p class="text-xs text-muted-foreground">Saving would delete now: events {retentionPreview.events ?? 0}, transactions {retentionPreview.transactions ?? 0}, logs {retentionPreview.logs ?? 0}, source maps {retentionPreview.source_maps ?? 0}, check-ins {retentionPreview.check_ins ?? 0} rows.</p>{/if}
            {/if}
            <div class="flex gap-2">
              <Button size="sm" disabled={retentionBusy || !retentionDirty || !retentionValid} on:click={saveRetentionSettings}>{retentionBusy ? "Saving…" : "Save"}</Button>
              <Button size="sm" variant="outline" on:click={() => { showRetention = false; editingProject = null; }}>Cancel</Button>
            </div>
          </div>
        </Dialog>
      {/if}
      {#if showDeleteData}
        <ConfirmDialog open={true} title="Delete old data now?" description="Enforces the saved retention immediately in the background. This cannot be undone." confirmLabel="Delete now" busy={retentionBusy} onConfirm={async () => { showDeleteData = false; await runRetentionNow(); }} onCancel={() => (showDeleteData = false)} />
      {/if}
    </div>
        {/if}
      </div>
    </div>
  {/if}
</div>
