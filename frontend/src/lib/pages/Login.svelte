<script lang="ts">
  import { onMount } from "svelte";
  import { api, ApiError, type SSOConfig, type PasskeyConfig, type PasskeyLoginBegin } from "$lib/api";
  import { conditionalMediationAvailable, getPasskey } from "$lib/webauthn";
  import { createCodeCopier } from "$lib/clipboard";
  import * as Card from "$lib/components/ui/card/index.js";
  import * as Alert from "$lib/components/ui/alert/index.js";
  import Input from "$lib/components/input.svelte";
  import Button from "$lib/components/button.svelte";
  import TwoFASetup from "$lib/components/TwoFASetup.svelte";
  import { TriangleAlert, KeyRound, Check, Fingerprint, LifeBuoy } from "lucide-svelte";
  import logoUrl from "$lib/assets/splat-long.png";

  export let onLoggedIn: () => void;

  let username = "";
  let password = "";
  let error = "";
  let busy = false;

  // Password step done; waiting on the second factor (or enrollment).
  let challenge: string | null = null;
  let enrollRequired = false;
  let code = "";
  const { copied, copyCode } = createCodeCopier();
  let recoveryCodes: string[] | null = null;

  let sso: SSOConfig | null = null;
  let passkeyConfig: PasskeyConfig | null = null;
  let passkeyBusy = false;
  let recoveryMode = false;
  let recoveryCode = "";
  let recoveryUsername = "";

  const ssoErrors: Record<string, string> = {
    provider: "The identity provider denied the request.",
    state: "The sign-in attempt expired or was tampered with. Try again.",
    exchange: "Could not complete sign-in with the identity provider.",
    verify: "The identity provider response was invalid.",
    email: "No verified email address was provided. Check your identity provider account.",
    notprovisioned: "This identity has no account yet. Ask an administrator to pre-create one, or enable auto-provisioning.",
    conflict: "This identity is already linked to another account. Contact your administrator.",
    server: "Single sign-on failed. Contact your administrator.",
  };

  onMount(async () => {
    const params = new URLSearchParams(window.location.search);
    const ssoError = params.get("ssoError");
    if (ssoError) {
      error = ssoErrors[ssoError] ?? "Single sign-on failed.";
      window.history.replaceState({}, "", "/login");
    }
    // An SSO login that needs the local second factor arrives here with a
    // signed challenge instead of a session (provider MFA not asserted).
    const pendingChallenge = params.get("challenge");
    if (pendingChallenge) {
      challenge = pendingChallenge;
      enrollRequired = params.get("enroll") === "1";
      username = params.get("username") ?? "";
      window.history.replaceState({}, "", "/login");
    }
    try {
      sso = await api.ssoConfig();
    } catch {
      sso = null;
    }
    try {
      passkeyConfig = await api.passkeyConfig();
      // Native autofill: ask the browser for passkeys attached to the
      // username field. A cancelled/silent attempt is not an error.
      if (passkeyConfig.enabled && (await conditionalMediationAvailable())) {
        const begin = await api.passkeyLoginBegin(true);
        void completePasskeyLogin(begin, true);
      }
    } catch {
      passkeyConfig = null;
    }
  });

  async function completePasskeyLogin(begin: PasskeyLoginBegin, quiet = false) {
    passkeyBusy = true;
    error = "";
    try {
      const credential = await getPasskey(begin.publicKey, begin.mediation);
      await api.passkeyLoginFinish(begin.ceremony, credential);
      onLoggedIn();
    } catch (err) {
      if (!quiet) {
        error =
          err instanceof DOMException && err.name === "NotAllowedError"
            ? "Passkey sign-in was cancelled. Pick a passkey or use your password."
            : err instanceof Error
              ? err.message
              : "Passkey sign-in failed. Try your password instead.";
      }
    } finally {
      passkeyBusy = false;
    }
  }

  async function signInWithPasskey() {
    passkeyBusy = true;
    error = "";
    try {
      const begin = await api.passkeyLoginBegin(false);
      await completePasskeyLogin(begin);
    } catch {
      error = "Could not start passkey sign-in. Try your password instead.";
      passkeyBusy = false;
    }
  }

  async function submitRecovery(e: Event) {
    e.preventDefault();
    busy = true;
    error = "";
    try {
      await api.passkeyRecoveryLogin(recoveryUsername, recoveryCode);
      onLoggedIn();
    } catch (err) {
      error =
        err instanceof ApiError && err.status === 401
          ? "That recovery code is invalid or was already used. Each code works once."
          : "Could not sign in with a recovery code. Ask an admin to reset your passkeys if you have none left.";
    } finally {
      busy = false;
    }
  }

  async function submit(e: Event) {
    e.preventDefault();
    busy = true;
    error = "";
    try {
      const res = await api.login(username, password);
      if (res.twoFactorRequired && res.challenge) {
        challenge = res.challenge;
        enrollRequired = !!res.enrollRequired;
      } else {
        onLoggedIn();
      }
    } catch (err) {
      error = err instanceof ApiError ? "Invalid username or password." : "Login failed.";
    } finally {
      busy = false;
    }
  }

  async function submitCode(e: Event) {
    e.preventDefault();
    if (!challenge) return;
    busy = true;
    error = "";
    try {
      await api.login2fa(challenge, code);
      onLoggedIn();
    } catch (err) {
      error =
        err instanceof ApiError && err.status === 401
          ? "Invalid code. Try the current code from your authenticator app, or a recovery code."
          : err instanceof Error
            ? err.message
            : "Verification failed.";
    } finally {
      busy = false;
    }
  }

  function enrolled(codes: string[]) {
    // Enrollment during login already issued the session server-side.
    recoveryCodes = codes;
  }

  function back() {
    challenge = null;
    enrollRequired = false;
    code = "";
    error = "";
    recoveryCodes = null;
  }

</script>

<div class="flex min-h-screen items-center justify-center p-4">
  <Card.Root class="w-full max-w-sm gap-0">
    <Card.Header class="pb-6">
      <img src={logoUrl} alt="Splat" width="544" height="160" class="h-10 w-auto max-w-full self-start object-contain" />
      <div>
        <Card.Description>
          {#if recoveryCodes}Save your recovery codes
          {:else if recoveryMode}Recover a passwordless account
          {:else if challenge && enrollRequired}Set up two-factor authentication
          {:else if challenge}Two-factor authentication
          {:else}Sign in to continue{/if}
        </Card.Description>
      </div>
    </Card.Header>
    <Card.Content>
      {#if recoveryCodes}
        <div class="space-y-4">
          <Alert.Root>
            <KeyRound />
            <Alert.Title>One-time only</Alert.Title>
            <Alert.Description>These recovery codes replace your authenticator if you lose it. Each works once — store them somewhere safe.</Alert.Description>
          </Alert.Root>
          <ul class="space-y-1">
            {#each recoveryCodes as c}
              <li>
                <button
                  class="flex w-full items-center justify-between gap-2 rounded-md bg-muted px-2 py-1.5 font-mono text-xs hover:bg-muted/70"
                  title="Copy"
                  on:click={() => copyCode(c)}
                >
                  <span>{c}</span>
                  {#if $copied[c]}<Check class="size-4" />{:else}<span class="text-muted-foreground">copy</span>{/if}
                </button>
              </li>
            {/each}
          </ul>
          <Button class="w-full" on:click={onLoggedIn}>I've saved them — continue</Button>
        </div>
      {:else if challenge && enrollRequired}
        <TwoFASetup {challenge} submitLabel="Verify & sign in" onDone={enrolled} />
        <button class="mt-3 w-full text-center text-xs text-muted-foreground hover:text-foreground" on:click={back}>Back to sign-in</button>
      {:else if challenge}
        <form on:submit={submitCode} class="space-y-4">
          <div class="space-y-2">
            <label class="text-sm font-medium" for="code">Authenticator or recovery code</label>
            <Input name="code" bind:value={code} required placeholder="123456" autocomplete="one-time-code" />
            <p class="text-xs text-muted-foreground">Signed in as {username} — enter the 6-digit code from your authenticator app, or a recovery code.</p>
          </div>
          {#if error}
            <Alert.Root variant="destructive">
              <TriangleAlert />
              <Alert.Title>Verification failed</Alert.Title>
              <Alert.Description>{error}</Alert.Description>
            </Alert.Root>
          {/if}
          <Button type="submit" disabled={busy} class="w-full">{busy ? "Verifying…" : "Verify"}</Button>
          <button type="button" class="w-full text-center text-xs text-muted-foreground hover:text-foreground" on:click={back}>Back to sign-in</button>
        </form>
      {:else}
        {#if sso?.enabled}
          <div class="space-y-4">
            <Button class="w-full" variant={sso.passwordLoginDisabled ? "default" : "outline"} on:click={() => (window.location.href = "/api/v1/sso/login")}>
              Sign in with {sso.name || "SSO"}
            </Button>
            {#if !sso.passwordLoginDisabled && !recoveryMode}
              <div class="flex items-center gap-2 text-xs text-muted-foreground">
                <span class="h-px flex-1 bg-border"></span> or with password <span class="h-px flex-1 bg-border"></span>
              </div>
            {/if}
          </div>
        {/if}
        {#if passkeyConfig?.enabled && !recoveryMode}
          <div class={sso?.enabled ? "mt-4 space-y-1" : "space-y-1"}>
            <Button class="w-full" variant="outline" disabled={passkeyBusy} on:click={signInWithPasskey}>
              <Fingerprint class="size-4" /> {passkeyBusy ? "Waiting for your passkey…" : "Sign in with a passkey"}
            </Button>
            <p class="text-center text-xs text-muted-foreground">
              Uses your device's biometrics, PIN or security key — no password needed.
            </p>
          </div>
        {/if}
        {#if recoveryMode}
          <form on:submit={submitRecovery} class="space-y-4">
            <div class="space-y-2">
              <label class="text-sm font-medium" for="recovery-username">Username</label>
              <Input id="recovery-username" name="username" bind:value={recoveryUsername} required placeholder="admin" autocomplete="username" />
              <label class="text-sm font-medium" for="recovery-code">Passkey recovery code</label>
              <Input id="recovery-code" name="code" bind:value={recoveryCode} required placeholder="abcde-12345" autocomplete="one-time-code" />
              <p class="text-xs text-muted-foreground">For passwordless accounts that lost every passkey. Each code works once.</p>
            </div>
            {#if error}
              <Alert.Root variant="destructive">
                <TriangleAlert />
                <Alert.Title>Recovery failed</Alert.Title>
                <Alert.Description>{error}</Alert.Description>
              </Alert.Root>
            {/if}
            <Button type="submit" disabled={busy} class="w-full">{busy ? "Checking code…" : "Sign in with recovery code"}</Button>
            <button type="button" class="w-full text-center text-xs text-muted-foreground hover:text-foreground" on:click={() => { recoveryMode = false; error = ""; }}>Back to sign-in</button>
          </form>
        {:else if !(sso?.enabled && sso.passwordLoginDisabled)}
          <form on:submit={submit} class="space-y-4">
            <div class="space-y-2">
              <label class="text-sm font-medium" for="username">Username</label>
              <Input name="username" bind:value={username} required placeholder="admin" autocomplete="username webauthn" />
            </div>
            <div class="space-y-2">
              <label class="text-sm font-medium" for="password">Password</label>
              <Input name="password" type="password" bind:value={password} required placeholder="••••••••" autocomplete="current-password" />
            </div>
            {#if error}
              <Alert.Root variant="destructive">
                <TriangleAlert />
                <Alert.Title>Sign-in failed</Alert.Title>
                <Alert.Description>{error}</Alert.Description>
              </Alert.Root>
            {/if}
            <Button type="submit" disabled={busy} class="w-full">{busy ? "Signing in…" : "Sign in"}</Button>
          </form>
          {#if passkeyConfig?.enabled}
            <button type="button" class="mt-3 flex w-full items-center justify-center gap-1.5 text-center text-xs text-muted-foreground hover:text-foreground" on:click={() => { recoveryMode = true; recoveryUsername = username; error = ""; }}>
              <LifeBuoy class="size-3.5" /> Lost all your passkeys? Use a recovery code
            </button>
          {/if}
        {:else if error}
          <Alert.Root variant="destructive">
            <TriangleAlert />
            <Alert.Title>Sign-in failed</Alert.Title>
            <Alert.Description>{error}</Alert.Description>
          </Alert.Root>
        {/if}
      {/if}
    </Card.Content>
  </Card.Root>
</div>
