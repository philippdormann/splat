// Opt-in dogfooding: when the server runs with SPLAT_SELF_DSN, GET
// /api/v1/meta exposes that DSN and the dashboard reports its own browser
// errors through the official Sentry browser SDK. Every step is best-effort:
// telemetry setup must never break the app it reports on.

interface Meta {
  selfDsn?: string;
  version?: string;
}

export interface SelfReportingOptions {
  dsn: string;
  release: string;
}

// selfReportingOptions turns the public meta response into SDK init options,
// returning null when self-reporting is disabled on the server.
export function selfReportingOptions(meta: Meta): SelfReportingOptions | null {
  if (!meta.selfDsn) return null;
  return {
    dsn: meta.selfDsn,
    release: `splat@${meta.version || "dev"}`,
  };
}

export async function initSelfReporting(): Promise<void> {
  try {
    const res = await fetch("/api/v1/meta");
    if (!res.ok) return;
    const options = selfReportingOptions((await res.json()) as Meta);
    if (!options) return;
    // Lazy import: instances without SPLAT_SELF_DSN never download the SDK.
    const Sentry = await import("@sentry/browser");
    Sentry.init({
      ...options,
      initialScope: { tags: { component: "frontend" } },
    });
  } catch {
    // Reporting is optional: a failed fetch or init is not an app error.
  }
}
