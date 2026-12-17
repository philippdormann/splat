<script lang="ts">
  import { onDestroy, onMount, tick, type Component } from "svelte";
  import {
    LayoutDashboard,
    TriangleAlert,
    Folder,
    FolderPlus,
    Settings,
    ShieldCheck,
    ListChecks,
    LogOut,
    Menu,
    ChevronDown,
    Plus,
    Download,
    Search,
    Clock,
    Bot,
    Settings2,
  } from "lucide-svelte";
  import { api, onUnauthorized, type MeResponse } from "$lib/api";
  import { clock24h } from "$lib/time";
  import { loadSidebarPrefs, saveSidebarPrefs, visibleSidebarProjects, type SidebarPrefs, type SidebarProject } from "$lib/sidebar";
  import logoUrl from "$lib/assets/splat-long.png";
  import ProjectLogo from "$lib/components/ProjectLogo.svelte";
  import SidebarCustomizer from "$lib/components/SidebarCustomizer.svelte";
  import LoadingScreen from "$lib/components/LoadingScreen.svelte";
  import { Toaster, toast } from "svelte-sonner";
  import * as DropdownMenu from "$lib/components/ui/dropdown-menu/index.js";
  import Login from "$lib/pages/Login.svelte";
  import InvitePage from "$lib/pages/Invite.svelte";
  // Authenticated pages load lazily per route: the entry chunk (which
  // every visitor incl. the unauthenticated login page downloads) must
  // not carry Settings, charts and every project sub-page with it.
  const pageLoaders = {
    dashboard: () => import("$lib/pages/Dashboard.svelte"),
    issues: () => import("$lib/pages/Issues.svelte"),
    triage: () => import("$lib/pages/TriageQueue.svelte"),
    issueDetail: () => import("$lib/pages/IssueDetail.svelte"),
    projects: () => import("$lib/pages/Projects.svelte"),
    projectNew: () => import("$lib/pages/ProjectNew.svelte"),
    projectDetail: () => import("$lib/pages/ProjectDetail.svelte"),
    releases: () => import("$lib/pages/Releases.svelte"),
    releaseDetail: () => import("$lib/pages/ReleaseDetail.svelte"),
    traceDetail: () => import("$lib/pages/TraceDetail.svelte"),
    settings: () => import("$lib/pages/Settings.svelte"),
    security: () => import("$lib/pages/Security.svelte"),
    preferences: () => import("$lib/pages/Preferences.svelte"),
    assistants: () => import("$lib/pages/Assistants.svelte"),
  } as const;
  type PageKey = keyof typeof pageLoaders;
  import CommandPalette from "$lib/components/CommandPalette.svelte";
  import ShortcutsHelp from "$lib/components/ShortcutsHelp.svelte";

  // beforeinstallprompt is not in the DOM typings yet.
  interface BeforeInstallPromptEvent extends Event {
    prompt(): Promise<void>;
    readonly userChoice: Promise<{ outcome: "accepted" | "dismissed" }>;
  }

  // Per-route document title: SPA navigation must announce the new page
  // to tabs, screen readers, and history entries.
  function routeTitle(p: string): string {
    let t = "Not found";
    if (p === "/") t = "Dashboard";
    else if (p === "/issues") t = "Issues";
    else if (p.startsWith("/issues/")) t = "Issue";
    else if (p === "/triage") t = "Triage";
    else if (p === "/login") t = "Sign in";
    else if (p.startsWith("/invite/")) t = "Accept invite";
    else if (p === "/projects") t = "Projects";
    else if (p === "/projects/new") t = "New project";
    else if (p.startsWith("/projects/")) {
      if (p.includes("/releases/")) t = "Release";
      else if (p.endsWith("/releases")) t = "Releases";
      else if (p.endsWith("/logs")) t = "Logs";
      else if (p.endsWith("/traces")) t = "Traces";
      else if (p.includes("/traces/")) t = "Trace";
      else if (p.endsWith("/performance")) t = "Performance";
      else if (p.endsWith("/metrics")) t = "Metrics";
      else if (p.endsWith("/crons")) t = "Cron monitors";
      else t = "Project";
    } else if (p === "/settings") t = "Settings";
    else if (p === "/security") t = "Security";
    else if (p === "/preferences") t = "Preferences";
    else if (p === "/assistants") t = "Assistants";
    return `${t} · Splat`;
  }
  $: document.title = routeTitle(path);

  // Project context for the palette (releases group): /projects/:id…,
  // excluding /projects/new.
  $: paletteProjectId = (() => {
    if (!path.startsWith("/projects/")) return null;
    const seg = path.slice("/projects/".length).split("/")[0];
    return seg && seg !== "new" ? seg : null;
  })();

  let authed: boolean | null = null;
  let isAdmin = false;
  // Trailing slashes produce phantom routes ("/issues/" ≠ "/issues"),
  // so normalize once at every entry point.
  function cleanPath(p: string): string {
    return p.length > 1 && p.endsWith("/") ? p.slice(0, -1) : p;
  }
  let path = cleanPath(window.location.pathname);
  let search = window.location.search;
  let sidebarOpen = false;
  // The sidebar is only translate-hidden below md (at md+ it is sticky and
  // always visible via md:translate-x-0, regardless of sidebarOpen). Track
  // that breakpoint so `inert` applies exactly when it is visually hidden —
  // gating on !sidebarOpen alone would inert the desktop sidebar.
  const viewportMq = window.matchMedia("(max-width: 767px)");
  let isMobile = viewportMq.matches;
  function onViewportChange(e: MediaQueryListEvent) {
    isMobile = e.matches;
  }
  let paletteOpen = false;
  let shortcutsOpen = false;
  let gPending = false;
  let gTimer: ReturnType<typeof setTimeout>;
  type NavProject = SidebarProject & { logo?: string; platform?: string };
  let navProjects: NavProject[] = [];
  let prefs: SidebarPrefs = loadSidebarPrefs();
  let customizerOpen = false;
  $: visibleNavProjects = visibleSidebarProjects(navProjects, prefs);
  $: saveSidebarPrefs(prefs);
  let deferredInstall: BeforeInstallPromptEvent | null = null;
  let installAvailable = false;
  let installPending = false;

  function isStandalone(): boolean {
    return (
      window.matchMedia("(display-mode: standalone)").matches ||
      (navigator as Navigator & { standalone?: boolean }).standalone === true
    );
  }

  function onBeforeInstallPrompt(e: Event) {
    if (isStandalone()) return;
    e.preventDefault();
    deferredInstall = e as BeforeInstallPromptEvent;
    installAvailable = true;
  }

  function onAppInstalled() {
    deferredInstall = null;
    installAvailable = false;
    installPending = false;
  }

  async function installApp() {
    if (!deferredInstall || installPending) return;
    const promptEvent = deferredInstall;
    deferredInstall = null;
    installAvailable = false;
    installPending = true;
    try {
      await promptEvent.prompt();
      const choice = await promptEvent.userChoice;
      if (choice.outcome === "accepted") {
        toast.success("Splat installed. Launch it from your home screen.");
      }
    } catch {
      toast.error("Could not install Splat. Try again from the browser menu.");
    } finally {
      installPending = false;
    }
  }

  async function loadNavProjects() {
    try {
      const list = await api.projects();
      navProjects = list.map((p) => ({
        id: p.id,
        name: p.name,
        logo: p.logo,
        platform: p.platform,
        activity: p.events7d,
      }));
    } catch {
      navProjects = [];
    }
  }

  // Single place that applies /me to client state. Called on initial load and
  // immediately after sign-in, so the clock format never waits for a reload.
  function applyMe(me: MeResponse) {
    authed = me.authenticated;
    isAdmin = me.role === "admin";
    clock24h.set(me.clock24h ?? null);
  }

  // Full auto theme: follow the OS color scheme, live. No manual toggle,
  // no stored preference.
  function applyTheme(e?: MediaQueryListEvent) {
    const dark = e ? e.matches : window.matchMedia("(prefers-color-scheme: dark)").matches;
    document.documentElement.classList.toggle("dark", dark);
  }

  onMount(async () => {
    applyTheme();
    // Any 401 outside the auth flows means the session died mid-use:
    // drop auth state and bounce to login instead of error banners.
    onUnauthorized(() => {
      const p = window.location.pathname;
      if (p === "/login" || p.startsWith("/invite/")) return;
      authed = false;
      isAdmin = false;
      clock24h.set(null);
      navigate("/login");
    });
    const mq = window.matchMedia("(prefers-color-scheme: dark)");
    const onChange = (e: MediaQueryListEvent) => applyTheme(e);
    mq.addEventListener("change", onChange);
    viewportMq.addEventListener("change", onViewportChange);
    window.addEventListener("beforeinstallprompt", onBeforeInstallPrompt);
    window.addEventListener("appinstalled", onAppInstalled);
    window.addEventListener("popstate", () => {
      path = cleanPath(window.location.pathname);
      search = window.location.search;
      focusMain();
    });
    try {
      applyMe(await api.me());
      if (authed) loadNavProjects();
    } catch {
      authed = false;
    }
  });

  onDestroy(() => {
    clearTimeout(gTimer);
    viewportMq.removeEventListener("change", onViewportChange);
    window.removeEventListener("beforeinstallprompt", onBeforeInstallPrompt);
    window.removeEventListener("appinstalled", onAppInstalled);
  });

  // Move keyboard/screen-reader focus to the new page on route change;
  // without this, focus stays in the persistent sidebar and the next Tab
  // continues from there instead of the page just opened.
  async function focusMain() {
    await tick();
    document.getElementById("main-content")?.focus({ preventScroll: true });
  }

  // Route -> lazy page + props. This mirrors the exact branch order the
  // template used when every page was a static import.
  function resolvePage(p: string): { key: PageKey; props: Record<string, unknown> } | null {
    if (p === "/") return { key: "dashboard", props: { navigate } };
    if (p === "/issues") return { key: "issues", props: { navigate, urlSearch: search } };
    if (p === "/triage") return { key: "triage", props: { navigate } };
    if (p.startsWith("/issues/"))
      return { key: "issueDetail", props: { id: p.slice("/issues/".length), navigate, urlSearch: search } };
    if (p === "/projects") return { key: "projects", props: { navigate } };
    if (p === "/projects/new") return { key: "projectNew", props: { navigate } };
    if (p.startsWith("/projects/")) {
      if (p.includes("/releases/")) {
        const relParts = p.slice("/projects/".length).split("/releases/");
        return {
          key: "releaseDetail",
          props: { id: relParts[0], release: decodeURIComponent(relParts[1] ?? ""), navigate },
        };
      }
      if (p.endsWith("/releases"))
        return { key: "releases", props: { id: p.slice("/projects/".length, -"/releases".length), navigate } };
      if (p.endsWith("/logs"))
        return { key: "projectDetail", props: { id: p.slice("/projects/".length, -"/logs".length), navigate, initialTab: "logs" } };
      if (p.endsWith("/traces"))
        return { key: "projectDetail", props: { id: p.slice("/projects/".length, -"/traces".length), navigate, initialTab: "traces" } };
      if (p.endsWith("/performance"))
        return { key: "projectDetail", props: { id: p.slice("/projects/".length, -"/performance".length), navigate, initialTab: "performance" } };
      if (p.endsWith("/metrics"))
        return { key: "projectDetail", props: { id: p.slice("/projects/".length, -"/metrics".length), navigate, initialTab: "metrics" } };
      if (p.endsWith("/crons"))
        return { key: "projectDetail", props: { id: p.slice("/projects/".length, -"/crons".length), navigate, initialTab: "crons" } };
      if (p.includes("/traces/")) {
        const parts = p.slice("/projects/".length).split("/traces/");
        return { key: "traceDetail", props: { id: parts[0], traceId: decodeURIComponent(parts[1] ?? ""), navigate } };
      }
      return { key: "projectDetail", props: { id: p.slice("/projects/".length), navigate } };
    }
    if (p === "/settings") return { key: "settings", props: { navigate } };
    if (p === "/security") return { key: "security", props: {} };
    if (p === "/preferences") return { key: "preferences", props: {} };
    if (p === "/assistants") return { key: "assistants", props: { navigate } };
    return null;
  }

  let PageComp: Component<any> | null = null;
  let loadedPath = "";
  let pageProps: Record<string, unknown> = {};
  let loadFailed = false;
  function retryPageLoad() {
    try {
      sessionStorage.removeItem("splat-chunk-reload");
    } catch {
      /* storage unavailable */
    }
    window.location.reload();
  }
  $: {
    const route = resolvePage(path);
    if (route) {
      pageProps = route.props;
      loadFailed = false;
      const forPath = path;
      pageLoaders[route.key]()
        .then((m) => {
          // A slower chunk for a previous route must not overwrite the
          // page the user has since navigated to.
          if (forPath === path) {
            PageComp = m.default;
            loadedPath = forPath;
            try {
              sessionStorage.removeItem("splat-chunk-reload");
            } catch {
              /* storage unavailable */
            }
          }
        })
        .catch(() => {
          if (forPath !== path) return;
          // A tab left open across a deploy requests chunk hashes that no
          // longer exist. Reload once onto the current build; if the chunk
          // still fails, show an error instead of spinning forever.
          let retried = true;
          try {
            retried = sessionStorage.getItem("splat-chunk-reload") === "1";
            if (!retried) sessionStorage.setItem("splat-chunk-reload", "1");
          } catch {
            /* keep retried=true: no reload loop without storage */
          }
          if (!retried) window.location.reload();
          else loadFailed = true;
        });
    }
  }

  export function navigate(to: string) {
    const qi = to.indexOf("?");
    const rawPath = qi < 0 ? to : to.slice(0, qi);
    const searchPart = qi < 0 ? "" : to.slice(qi);
    const clean = cleanPath(rawPath);
    const changed = clean !== path;
    window.history.pushState({}, "", clean + searchPart);
    path = clean;
    search = searchPart;
    sidebarOpen = false;
    window.scrollTo(0, 0);
    if (changed) focusMain();
  }

  async function logout() {
    await api.logout();
    authed = false;
    isAdmin = false;
    clock24h.set(null);
    navigate("/login");
  }

  function onGlobalKeydown(e: KeyboardEvent) {
    if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
      e.preventDefault();
      if (authed) paletteOpen = !paletteOpen;
      return;
    }
    if (e.key === "Escape") {
      if (shortcutsOpen) shortcutsOpen = false;
      else if (sidebarOpen) sidebarOpen = false;
      return;
    }
    // g-sequences and ? (ignored while typing).
    const tag = (e.target as HTMLElement | null)?.tagName;
    if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || !authed || paletteOpen || shortcutsOpen) return;
    if (e.metaKey || e.ctrlKey || e.altKey) return;
    if (gPending) {
      gPending = false;
      clearTimeout(gTimer);
      const k = e.key.toLowerCase();
      if (k === "d") navigate("/");
      else if (k === "i") navigate("/issues");
      else if (k === "t") navigate("/triage");
      else if (k === "p") navigate("/projects");
      else if (k === "s") navigate("/settings");
      return;
    }
    if (e.key === "?") {
      shortcutsOpen = true;
      return;
    }
    if ((e.key === "g" || e.key === "G") && !e.shiftKey) {
      gPending = true;
      clearTimeout(gTimer);
      gTimer = setTimeout(() => (gPending = false), 800);
    }
  }

  $: if (authed === false && path !== "/login" && !path.startsWith("/invite/")) {
    navigate("/login");
  }

  $: if (authed && path === "/login") {
    navigate("/");
  }

  function navClass(active: boolean) {
    return (
      "flex items-center gap-2 rounded-md px-3 py-2 text-sm font-medium transition-colors " +
      (active
        ? "bg-primary text-primary-foreground"
        : "text-zinc-400 hover:bg-white/10 hover:text-white")
    );
  }

  function tabClass(active: boolean) {
    return (
      "flex flex-1 flex-col items-center gap-1 py-2 text-[11px] font-medium transition-colors " +
      (active ? "text-link" : "text-muted-foreground")
    );
  }
</script>

<svelte:window onkeydown={onGlobalKeydown} />

{#if path.startsWith("/invite/")}
  <InvitePage token={path.slice("/invite/".length)} {navigate} />
{:else if authed === null}
  <LoadingScreen label="Checking your session…" />
{:else if !authed}
  <Login onLoggedIn={async () => { authed = true; try { applyMe(await api.me()); } catch { isAdmin = false; clock24h.set(null); } loadNavProjects(); navigate("/"); }} />
{:else}
  <a href="#main-content" class="sr-only focus:not-sr-only focus:absolute focus:left-4 focus:top-4 focus:z-50 focus:rounded-md focus:bg-primary focus:px-4 focus:py-2 focus:text-sm focus:font-medium focus:text-primary-foreground">Skip to content</a>
  <CommandPalette bind:open={paletteOpen} {navigate} {logout} projectId={paletteProjectId} onShortcuts={() => (shortcutsOpen = true)} />
  <ShortcutsHelp bind:open={shortcutsOpen} />
  <SidebarCustomizer
    open={customizerOpen}
    projects={navProjects}
    {prefs}
    onChange={(next) => (prefs = next)}
    onClose={() => (customizerOpen = false)}
  />
  <div class="flex min-h-screen">
    {#if sidebarOpen}
      <button aria-label="Close menu" class="fixed inset-0 z-10 bg-black/50 md:hidden" on:click={() => (sidebarOpen = false)}></button>
    {/if}
    <aside id="app-sidebar" inert={isMobile && !sidebarOpen} aria-hidden={isMobile && !sidebarOpen ? true : undefined} class={`fixed inset-y-0 left-0 z-20 flex w-60 flex-col overflow-hidden border-r border-zinc-800 bg-zinc-950 p-4 text-zinc-200 transition-transform md:sticky md:top-0 md:h-screen md:shrink-0 md:translate-x-0 ${sidebarOpen ? "translate-x-0" : "-translate-x-full"}`}>
      <div class="mb-4 flex shrink-0 items-center gap-2"><img src={logoUrl} alt="Splat" width="544" height="160" class="h-10 w-auto shrink-0 object-contain" /></div>
      <nav class="min-h-0 flex-1 space-y-1 overflow-y-auto">
        <a href="/" aria-current={path === "/" ? "page" : undefined} class={navClass(path === "/")} on:click|preventDefault={() => navigate("/")}><LayoutDashboard class="h-4 w-4" /> Dashboard</a>
        <a href="/issues" aria-current={path.startsWith("/issues") ? "page" : undefined} class={navClass(path.startsWith("/issues"))} on:click|preventDefault={() => navigate("/issues")}><TriangleAlert class="h-4 w-4" /> Issues</a>
        <a href="/triage" aria-current={path === "/triage" ? "page" : undefined} class={navClass(path === "/triage")} on:click|preventDefault={() => navigate("/triage")}><ListChecks class="h-4 w-4" /> Triage</a>
        <DropdownMenu.Root>
          <DropdownMenu.Trigger
            class={path.startsWith("/projects") ? "bg-primary text-primary-foreground" : "text-zinc-400 hover:bg-white/10 hover:text-white"}
            onclick={loadNavProjects}
          >
            <Folder class="h-4 w-4" />
            <span class="flex-1 text-left">Projects</span>
            <ChevronDown class="h-3.5 w-3.5 opacity-60" />
          </DropdownMenu.Trigger>
          <DropdownMenu.Content side="right" align="start" class="w-56">
            <DropdownMenu.Label>Projects</DropdownMenu.Label>
            <DropdownMenu.Item onSelect={() => navigate("/projects")}>
              <Folder class="h-4 w-4" /><span>All projects</span>
            </DropdownMenu.Item>
            {#if visibleNavProjects.length}
              <DropdownMenu.Separator />
              {#each visibleNavProjects as p (p.id)}
                <DropdownMenu.Item onSelect={() => navigate(`/projects/${p.id}`)}>
                  <ProjectLogo logo={p.logo ?? ""} platform={p.platform ?? ""} size={16} />
                  <span class="truncate">{p.name}</span>
                </DropdownMenu.Item>
              {/each}
            {/if}
            <DropdownMenu.Separator />
            <DropdownMenu.Item onSelect={() => (customizerOpen = true)}>
              <Settings2 class="h-4 w-4" /><span>Customize sidebar</span>
            </DropdownMenu.Item>
            {#if isAdmin}
              <DropdownMenu.Separator />
              <DropdownMenu.Item onSelect={() => navigate("/projects/new")}>
                <Plus class="h-4 w-4" /><span>New project</span>
              </DropdownMenu.Item>
            {/if}
          </DropdownMenu.Content>
        </DropdownMenu.Root>
        {#if isAdmin}
          <a href="/settings" aria-current={path === "/settings" ? "page" : undefined} class={navClass(path === "/settings")} on:click|preventDefault={() => navigate("/settings")}><Settings class="h-4 w-4" /> Settings</a>
        {/if}
        <a href="/security" aria-current={path === "/security" ? "page" : undefined} class={navClass(path === "/security")} on:click|preventDefault={() => navigate("/security")}><ShieldCheck class="h-4 w-4" /> Security</a>
        <a href="/preferences" aria-current={path === "/preferences" ? "page" : undefined} class={navClass(path === "/preferences")} on:click|preventDefault={() => navigate("/preferences")}><Clock class="h-4 w-4" /> Preferences</a>
        <a href="/assistants" aria-current={path === "/assistants" ? "page" : undefined} class={navClass(path === "/assistants")} on:click|preventDefault={() => navigate("/assistants")}><Bot class="h-4 w-4" /> Assistants</a>
      </nav>
      <div class="mt-auto shrink-0 space-y-1 border-t border-zinc-800 pt-4">
        {#if installAvailable}
          <button class={`${navClass(false)} disabled:opacity-60`} disabled={installPending} on:click={installApp}>
            <Download class="h-4 w-4" /> {installPending ? "Installing…" : "Install app"}
          </button>
        {/if}
        <button class={navClass(false)} on:click={logout}><LogOut class="h-4 w-4" /> Log out</button>
      </div>
    </aside>

    <div class="flex min-w-0 flex-1 flex-col">
      <header class="flex items-center justify-between border-b border-border p-3">
        <button class="rounded-md p-2 hover:bg-muted md:hidden" on:click={() => (sidebarOpen = !sidebarOpen)} aria-label="Menu" aria-expanded={sidebarOpen} aria-controls="app-sidebar"><Menu class="h-5 w-5" /></button>
        <button class="hidden items-center gap-2 rounded-md border border-input px-2.5 py-1.5 text-xs text-muted-foreground hover:bg-muted md:flex" on:click={() => (paletteOpen = true)}>
          <span>Search or command…</span>
          <kbd class="rounded bg-muted px-1 font-mono">⌘K</kbd>
        </button>
      </header>
      <main id="main-content" tabindex="-1" class="mx-auto w-full max-w-6xl flex-1 p-4 pb-24 outline-none md:p-6">
        {#key path + search}
        {#if PageComp && loadedPath === path}
          <svelte:component this={PageComp} {...pageProps} />
        {:else if path === "/login"}
          <p class="p-6 text-sm text-muted-foreground">Redirecting…</p>
        {:else if loadFailed}
          <div class="flex flex-col items-center gap-3 py-16 text-center text-sm text-muted-foreground" role="alert">
            <p>This page failed to load — the app was probably updated in another tab. Reload to get the latest version.</p>
            <button class="rounded-md border border-input px-3 py-1.5 hover:bg-muted" on:click={retryPageLoad}>Reload</button>
          </div>
        {:else if resolvePage(path)}
          <div role="status" class="flex items-center justify-center gap-2 py-16 text-sm text-muted-foreground">
            <svg class="size-4 animate-spin" viewBox="0 0 24 24" fill="none" aria-hidden="true"><circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4" /><path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4z" /></svg>
            Loading page…
          </div>
        {:else}
          <p class="text-sm">Not found. <a href="/" class="underline" on:click|preventDefault={() => navigate("/")}>Home</a></p>
        {/if}
        {/key}
      </main>
    </div>
  </div>
{/if}
<Toaster richColors closeButton position="bottom-right" />
