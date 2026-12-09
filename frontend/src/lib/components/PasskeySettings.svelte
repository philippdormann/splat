<script lang="ts">
  import { onMount } from "svelte";
  import { api, type PasskeyRecord, type PasskeyStatus } from "$lib/api";
  import { createPasskey } from "$lib/webauthn";
  import { formatLocal, clock24h } from "$lib/time";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import { toast } from "svelte-sonner";
  import { Fingerprint, Plus, Trash2, TriangleAlert, KeyRound, Check, ShieldCheck } from "lucide-svelte";

  let status: PasskeyStatus | null = null;
  let loadError = "";
  let busy = "";
  let name = "";
  let password = "";
  let recoveryPassword = "";
  let pendingDelete: PasskeyRecord | null = null;
  let freshCodes: string[] | null = null;
  let copied: Record<string, boolean> = {};

  async function load() {
    try {
      status = await api.passkeyStatus();
      loadError = "";
    } catch (err) {
      loadError = err instanceof Error ? err.message : "Could not load passkeys.";
    }
  }

  onMount(load);

  function message(err: unknown, fallback: string): string {
    return err instanceof Error ? err.message : fallback;
  }

  function formatDate(value: string, pref: boolean | null): string {
    return value ? formatLocal(value, pref) : "never";
  }

  async function add(e: Event) {
    e.preventDefault();
    busy = "add";
    try {
      const begin = await api.passkeyRegisterBegin();
      const credential = await createPasskey(begin.publicKey);
      await api.passkeyRegisterFinish(begin.ceremony, name, credential);
      name = "";
      await load();
      toast.success("Passkey added. You can use it to sign in from now on.");
    } catch (err) {
      toast.error(
        err instanceof DOMException && err.name === "NotAllowedError"
          ? "Passkey setup was cancelled. Try again when you're ready."
          : message(err, "Could not add the passkey."),
      );
    } finally {
      busy = "";
    }
  }

  async function remove(passkey: PasskeyRecord) {
    busy = `delete-${passkey.id}`;
    try {
      await api.passkeyDelete(passkey.id);
      pendingDelete = null;
      await load();
      toast.success("Passkey removed.");
    } catch (err) {
      toast.error(message(err, "Could not remove the passkey."));
    } finally {
      busy = "";
    }
  }

  async function rename(passkey: PasskeyRecord) {
    const next = window.prompt("New name for this passkey:", passkey.name);
    if (next === null) return;
    const trimmed = next.trim();
    if (!trimmed || trimmed === passkey.name) return;
    busy = `rename-${passkey.id}`;
    try {
      await api.passkeyRename(passkey.id, trimmed);
      await load();
      toast.success("Passkey renamed.");
    } catch (err) {
      toast.error(message(err, "Could not rename the passkey."));
    } finally {
      busy = "";
    }
  }

  async function enablePasswordless(e: Event) {
    e.preventDefault();
    busy = "enable";
    try {
      const res = await api.passkeyPasswordlessEnable(password);
      password = "";
      freshCodes = res.recoveryCodes;
      await load();
      toast.success("Password sign-in is off. Store your new recovery codes.");
    } catch (err) {
      toast.error(message(err, "Could not switch to passkey-only sign-in."));
    } finally {
      busy = "";
    }
  }

  async function disablePasswordless(e: Event) {
    e.preventDefault();
    busy = "disable";
    try {
      await api.passkeyPasswordlessDisable(password);
      password = "";
      await load();
      toast.success("Password sign-in restored. Your passkeys still work.");
    } catch (err) {
      toast.error(message(err, "Could not restore password sign-in."));
    } finally {
      busy = "";
    }
  }

  async function regenerate(e: Event) {
    e.preventDefault();
    busy = "regen";
    try {
      const res = await api.passkeyRecoveryRegenerate(recoveryPassword);
      recoveryPassword = "";
      freshCodes = res.recoveryCodes;
      await load();
      toast.success("New recovery codes issued — the old ones no longer work.");
    } catch (err) {
      toast.error(message(err, "Could not issue new recovery codes."));
    } finally {
      busy = "";
    }
  }

  async function copyCode(code: string) {
    try {
      await navigator.clipboard.writeText(code);
      copied = { ...copied, [code]: true };
      setTimeout(() => (copied = { ...copied, [code]: false }), 2000);
    } catch {
      // Clipboard unavailable: the codes stay visible to copy manually.
    }
  }
</script>

<Card.Root class="gap-0">
  <Card.Header>
    <Card.Title class="flex items-center gap-2"><Fingerprint class="size-4" /> Passkeys</Card.Title>
    <Card.Description>
      Sign in with your device's biometrics, PIN or a security key. A passkey counts as two-factor authentication, so there is no extra code to enter.
    </Card.Description>
  </Card.Header>
  <Card.Content>
    {#if loadError}
      <Alert.Root variant="destructive">
        <TriangleAlert />
        <Alert.Title>Could not load passkeys</Alert.Title>
        <Alert.Description>{loadError}</Alert.Description>
      </Alert.Root>
    {:else if !status}
      <p class="text-sm text-muted-foreground">Loading passkeys…</p>
    {:else if !status.enabled}
      <Alert.Root>
        <TriangleAlert />
        <Alert.Title>Passkeys are unavailable</Alert.Title>
        <Alert.Description>Set SPLAT_PUBLIC_URL to the HTTPS address of this instance and restart Splat to enable passkeys.</Alert.Description>
      </Alert.Root>
    {:else}
      <div class="space-y-4">
        {#if status.passkeys.length === 0}
          <p class="rounded-md bg-muted px-3 py-2 text-sm text-muted-foreground">
            No passkeys yet. Add one to sign in without a password.
          </p>
        {:else}
          <ul class="divide-y divide-border rounded-md border">
            {#each status.passkeys as passkey (passkey.id)}
              <li class="flex flex-wrap items-center justify-between gap-2 px-3 py-2">
                <div class="min-w-0">
                  <p class="text-sm font-medium">{passkey.name}</p>
                  <p class="text-xs text-muted-foreground">
                    Added {formatDate(passkey.createdAt, $clock24h)} · last used {formatDate(passkey.lastUsedAt, $clock24h)}
                  </p>
                </div>
                {#if pendingDelete?.id === passkey.id}
                  <div class="flex items-center gap-2">
                    <span class="text-xs text-muted-foreground">Remove this passkey?</span>
                    <Button size="sm" variant="destructive" disabled={busy !== ""} on:click={() => remove(passkey)}>Remove</Button>
                    <Button size="sm" variant="outline" on:click={() => (pendingDelete = null)}>Cancel</Button>
                  </div>
                {:else}
                  <div class="flex items-center gap-2">
                    <Button size="sm" variant="outline" disabled={busy !== ""} on:click={() => rename(passkey)} aria-label={`Rename passkey ${passkey.name}`}>
                      Rename
                    </Button>
                    <Button size="sm" variant="outline" on:click={() => (pendingDelete = passkey)} aria-label={`Remove passkey ${passkey.name}`}>
                      <Trash2 class="size-3.5" /> Remove
                    </Button>
                  </div>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}

        <form on:submit={add} class="flex flex-wrap items-end gap-2">
          <div class="min-w-48 flex-1 space-y-1">
            <label class="text-xs" for="passkey-name">Passkey name</label>
            <Input id="passkey-name" bind:value={name} placeholder="MacBook, iPhone, YubiKey…" />
            <p class="text-xs text-muted-foreground">Your browser will ask you to verify yourself. The key stays on your device.</p>
          </div>
          <Button type="submit" size="sm" disabled={busy === "add"}>
            <Plus class="size-3.5" /> {busy === "add" ? "Waiting for your device…" : "Add passkey"}
          </Button>
        </form>

        <div class="border-t border-border pt-4">
          <div class="flex items-center gap-2">
            <ShieldCheck class="size-4 text-muted-foreground" />
            <p class="text-sm font-medium">Passwordless sign-in</p>
            {#if status.passwordless}<span class="rounded-md bg-green-600/15 px-1.5 py-0.5 text-[11px] font-medium text-green-700 dark:text-green-400">On</span>{/if}
          </div>
          {#if status.passwordless}
            <p class="mt-1 text-xs text-muted-foreground">
              Password sign-in is disabled for your account. {status.recoveryCodesRemaining} unused recovery code{status.recoveryCodesRemaining === 1 ? "" : "s"} remain.
            </p>
            <div class="mt-3 flex flex-wrap gap-2">
              <form on:submit={disablePasswordless} class="flex flex-wrap items-end gap-2">
                <div class="min-w-48 flex-1 space-y-1">
                  <label class="text-xs" for="pk-disable-pw">Confirm your password to restore password sign-in</label>
                  <Input id="pk-disable-pw" type="password" bind:value={password} required autocomplete="current-password" />
                </div>
                <Button type="submit" size="sm" variant="outline" disabled={busy === "disable"}>
                  {busy === "disable" ? "Working…" : "Restore password sign-in"}
                </Button>
              </form>
              <form on:submit={regenerate} class="flex flex-wrap items-end gap-2">
                <div class="min-w-48 flex-1 space-y-1">
                  <label class="text-xs" for="pk-regen-pw">Confirm your password to issue new recovery codes</label>
                  <Input id="pk-regen-pw" type="password" bind:value={recoveryPassword} required autocomplete="current-password" />
                </div>
                <Button type="submit" size="sm" variant="outline" disabled={busy === "regen"}>
                  {busy === "regen" ? "Working…" : "New recovery codes"}
                </Button>
              </form>
            </div>
          {:else}
            <p class="mt-1 text-xs text-muted-foreground">
              Add a passkey, then switch off password sign-in. Ten one-time recovery codes let you back in if you lose every device.
            </p>
            <form on:submit={enablePasswordless} class="mt-3 flex flex-wrap items-end gap-2">
              <div class="min-w-48 flex-1 space-y-1">
                <label class="text-xs" for="pk-enable-pw">Confirm your password to disable password sign-in</label>
                <Input id="pk-enable-pw" type="password" bind:value={password} required autocomplete="current-password" />
              </div>
              <Button type="submit" size="sm" variant="outline" disabled={busy === "enable" || status.passkeys.length === 0}>
                {busy === "enable" ? "Working…" : "Disable password sign-in"}
              </Button>
            </form>
            {#if status.passkeys.length === 0}
              <p class="mt-1 text-xs text-muted-foreground">Add a passkey first — this cannot be done with a password alone.</p>
            {/if}
          {/if}
        </div>
      </div>
    {/if}
  </Card.Content>
</Card.Root>

{#if freshCodes}
  <Card.Root class="gap-0">
    <Card.Header>
      <Card.Title class="flex items-center gap-2"><KeyRound class="size-4" /> Passkey recovery codes</Card.Title>
      <Alert.Root class="mt-2">
        <Alert.Description>Shown once — store them somewhere safe. Each code works a single time and signs you in if all passkeys are lost.</Alert.Description>
      </Alert.Root>
    </Card.Header>
    <Card.Content>
      <ul class="grid grid-cols-1 gap-1 sm:grid-cols-2">
        {#each freshCodes as code}
          <li>
            <button
              class="flex w-full items-center justify-between gap-2 rounded-md bg-muted px-2 py-1.5 font-mono text-xs hover:bg-muted/70"
              title="Copy"
              on:click={() => copyCode(code)}
            >
              <span>{code}</span>
              {#if copied[code]}<Check class="size-4" />{:else}<span class="text-muted-foreground">copy</span>{/if}
            </button>
          </li>
        {/each}
      </ul>
      <Button size="sm" variant="outline" class="mt-3" on:click={() => (freshCodes = null)}>I've saved them</Button>
    </Card.Content>
  </Card.Root>
{/if}
