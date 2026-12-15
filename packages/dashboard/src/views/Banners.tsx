// The connection banners (prototype component banner, states requests-disconnected and
// requests-version-changed; REQ-071, REQ-072, NFR-014), first in the toolbar band on every route,
// before the view's own notice and controls. Each is role=alert, says what happened and what to do,
// and offers one action.
//
// Offline: the core is not running, how to start it with a copy control, and the retry countdown of
// the backoff (logic/backoff.ts). The countdown is aria-live=off inside the alert, so a screen reader
// hears the banner once rather than every second. Version: the new core's version, read once from
// its meta, and Reload; the page shows what it loaded and makes no further data call.

import { useEffect, useState } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import { CopyButton } from "../components/CopyButton.tsx";
import { WarnIcon } from "../components/WarnIcon.tsx";
import { retryLabel } from "../logic/backoff.ts";
import { connection, coreUpdate, nextRetry } from "../state/connection.ts";

/** How often the countdown is redrawn, so its whole seconds turn on time. */
const TICK_MS = 250;

export function Banners({ version }: { version: string }) {
  const c = connection.value;
  if (c === "offline") return <OfflineBanner />;
  // The version banner waits for the one meta read (at most 1 s), so it is announced once, whole.
  const update = coreUpdate.value;
  if (c === "stale" && update !== null) return <VersionBanner from={version} to={update.version} />;
  return null;
}

function OfflineBanner() {
  const retry = nextRetry.value;
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    setNow(Date.now());
    const id = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(id);
  }, [retry]);
  return (
    <div class="banner banner-err" role="alert" data-testid="banner-offline">
      <PlugIcon />
      <div class="banner-text">
        <strong>rewynd core is not running</strong> — start it with <code class="mono">rewynd ui</code> or <code class="mono">rewynd serve</code>. Showing what was
        loaded before it stopped; it is marked stale.
      </div>
      <CopyButton text="rewynd ui" shows={<span class="mono">rewynd ui</span>} testid="req-copy-start-cmd" />
      <span class="banner-retry mono num" aria-live="off" data-testid="banner-retry">
        {retryLabel(retry, now)}
      </span>
    </div>
  );
}

/** What the page shows was loaded from the old core: the list, the load view's figures, or the page. */
function shownFrom(path: string, version: string): string {
  if (path === "/") return `The list below is from ${version} and is not refreshing.`;
  if (path === "/load") return `The figures below are from ${version} and are not refreshing.`;
  return `This page is from ${version} and is not refreshing.`;
}

function VersionBanner({ from, to }: { from: string; to: string | null }) {
  const { path } = useLocation();
  return (
    <div class="banner banner-info" role="alert" data-testid="banner-version">
      <WarnIcon />
      <div class="banner-text">
        <strong>{to === null ? "rewynd was updated" : `rewynd was updated to ${to}`}</strong> — reload to use the new version. {shownFrom(path, from)}
      </div>
      <button type="button" class="btn btn-primary btn-sm" data-testid="req-reload" onClick={() => location.reload()}>
        Reload
      </button>
    </div>
  );
}

/** The unplugged plug of the offline banner. Decorative: the banner's words carry it. */
function PlugIcon() {
  return (
    <svg class="btn-icon banner-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path d="M5.5 1.5v3M10.5 1.5v3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
      <path d="M3.5 4.5h9v2.5a4.5 4.5 0 0 1-9 0z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round" />
      <path d="M8 11.5v3" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
      <path d="M2 14 14 2" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" />
    </svg>
  );
}
