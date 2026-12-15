// The app shell (prototype rewynd-dashboard v1, component app-shell): the top bar with the brand
// and host, the Requests / Load views, the buffer reel, the connection tag, the theme control and
// the shortcuts key; the toolbar band, which holds the connection banners first on every route and
// then what the current view fills it with (the list's notice, filters and listbar); the working
// area; the status bar; the keyboard overlay; the agent menu and the clipboard's fallback dialog,
// one each for the page (REWYND-023); and the page's one toast. While the core cannot read its
// database, the store error stands in for the view on every route, with the band empty.
//
// The shell owns the page's one keydown listener, which hands each key to the shortcut registry
// (logic/shortcuts.ts) with the view it was pressed in, and binds the keys that work in any view:
// ? (the overlay), Shift S (the load view) and Esc in a detail (the span's attributes first, then
// back to the list).

import type { ComponentChildren } from "preact";
import { useEffect, useLayoutEffect, useRef } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import type { Meta } from "../api/types.ts";
import { CopyFallback } from "../components/CopyButton.tsx";
import { Toast } from "../components/Toast.tsx";
import { listPath } from "../logic/filtersUrl.ts";
import { bind, dispatch, type View as KeyView } from "../logic/shortcuts.ts";
import { blockedReason, capacity, connection, count, type ConnState } from "../state/connection.ts";
import { escapeDetail } from "../state/detail.ts";
import { detailFromList, filters } from "../state/list.ts";
import { nextTheme, setTheme, theme } from "../state/prefs.ts";
import { AgentMenu } from "./AgentMenu.tsx";
import { Banners } from "./Banners.tsx";
import { Help } from "./Help.tsx";
import { StatusBar } from "./StatusBar.tsx";
import { StoreError } from "./StoreError.tsx";

export type View = "requests" | "load";

export function viewOf(path: string): View {
  return path === "/load" ? "load" : "requests";
}

/** keyViewOf is where a key is pressed, for the shortcuts' scopes: the list, a detail, or another view. */
export function keyViewOf(path: string): KeyView {
  return path === "/" ? "list" : path.startsWith("/requests/") ? "detail" : "other";
}

/**
 * useBackToList is the way back from a detail (Esc, the crumbs, the Requests view control): to the
 * list's own history entry when the detail was opened from it, else to the list's address.
 */
export function useBackToList(): () => void {
  const { route } = useLocation();
  return () => (detailFromList.value ? history.back() : route(listPath(filters.peek())));
}

export function Shell({
  meta,
  toolbar,
  mainClass,
  children,
}: {
  meta: Meta;
  toolbar?: ComponentChildren;
  /** The working area's class: the detail's grid. */
  mainClass?: string;
  children?: ComponentChildren;
}) {
  const { path, route } = useLocation();
  const view = viewOf(path);
  const help = useRef<HTMLDialogElement>(null);
  const conn = connection.value;
  const storeError = conn === "store-error";
  // The load view needs figures from the core: none while it does not answer, or has nothing to measure.
  const loadBlocked = conn === "offline" || conn === "stale" || storeError ? blockedReason(conn) : count.value === 0 ? "Nothing to measure yet" : "";
  const loadDisabled = loadBlocked !== "";

  const openHelp = () => {
    const dialog = help.current;
    if (dialog && !dialog.open) dialog.showModal();
  };
  const openLoad = () => {
    if (!loadDisabled) route("/load");
  };
  // The list keeps its filters: its address is the one they make. A detail opened from the list
  // goes back to the list's own history entry.
  const openList = () => route(listPath(filters.peek()));
  const closeDetail = useBackToList();

  // One listener for every shortcut, in the view the page is on when the key is pressed (the
  // address changes before the next render). None fires while the developer types in a field or
  // a dialog is open (REQ-015 criterion 3).
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (dispatch(e, { view: keyViewOf(location.pathname), dialogOpen: document.querySelector("dialog[open]") !== null })) e.preventDefault();
    };
    addEventListener("keydown", onKey);
    return () => removeEventListener("keydown", onKey);
  }, []);

  useEffect(
    () =>
      bind({
        help: openHelp,
        load: () => (view === "load" ? false : openLoad()),
        // Esc closes the span's attributes first, then the detail.
        close: () => void (escapeDetail() || closeDetail()),
      }),
    [view, loadDisabled, route],
  );

  return (
    <div class="frame">
      <header class="topbar" data-testid="topbar">
        <span class="brand">
          <ReelIcon />
          <span class="brand-name">rewynd</span>
          <span class="brand-host mono" data-testid="brand-host">
            {hostOf(meta.ui_url)}
          </span>
        </span>
        <nav class="views" aria-label="Views">
          {path === "/" ? (
            <span class="view is-active" aria-current="page">
              Requests
            </span>
          ) : (
            // From a request's detail too: the pointer's way back to the list, as Esc is the keyboard's.
            <button
              type="button"
              class={view === "requests" ? "view is-active" : "view"}
              data-testid="load-nav-requests"
              onClick={view === "requests" ? closeDetail : openList}
            >
              Requests
            </button>
          )}
          {view === "load" ? (
            <span class="view is-active" aria-current="page">
              Load
            </span>
          ) : (
            <button
              type="button"
              class={loadDisabled ? "view is-disabled" : "view"}
              data-testid="req-nav-load"
              aria-disabled={loadDisabled ? "true" : undefined}
              aria-keyshortcuts="Shift+S"
              title={loadBlocked || undefined}
              onClick={openLoad}
            >
              Load <kbd aria-hidden="true">S</kbd>
            </button>
          )}
        </nav>
        <Reel n={count.value} cap={capacity.value} />
        <ConnTag state={conn} />
        <ThemeButton />
        <button
          type="button"
          class="ghost key-btn"
          data-testid="req-help"
          aria-label="Keyboard shortcuts"
          aria-keyshortcuts="?"
          onClick={openHelp}
        >
          ?
        </button>
      </header>
      <div class="toolbar">
        <Banners version={meta.version} />
        {!storeError && toolbar}
      </div>
      {storeError ? (
        <main class="center-main">
          <StoreError meta={meta} />
        </main>
      ) : (
        <main class={mainClass}>{children}</main>
      )}
      <StatusBar meta={meta} view={view} />
      <Help dialog={help} />
      <AgentMenu meta={meta} />
      <CopyFallback />
      <Toast />
    </div>
  );
}

/** The host and port the core reported for its dashboard, such as 127.0.0.1:4319. */
export function hostOf(uiURL: string): string {
  try {
    return new URL(uiURL).host;
  } catch {
    return uiURL;
  }
}

function ReelIcon() {
  return (
    <svg class="brand-icon" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
      <circle cx="12" cy="12" r="10" fill="none" stroke="currentColor" stroke-width="2" />
      <circle cx="12" cy="12" r="1.75" fill="currentColor" />
      <circle cx="12" cy="6.5" r="2" fill="currentColor" />
      <circle cx="17.23" cy="10.3" r="2" fill="currentColor" />
      <circle cx="15.23" cy="16.45" r="2" fill="currentColor" />
      <circle cx="8.77" cy="16.45" r="2" fill="currentColor" />
      <circle cx="6.77" cy="10.3" r="2" fill="currentColor" />
    </svg>
  );
}

/** The buffer reel: requests buffered against capacity. The count is shown as it is, even above capacity (REQ-004 criterion 3). */
function Reel({ n, cap }: { n: number | null; cap: number }) {
  const fill = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    // CSSOM, not a style attribute: style-src 'self' holds.
    if (fill.current) fill.current.style.width = `${n === null || cap <= 0 ? 0 : Math.min(100, (n / cap) * 100)}%`;
  }, [n, cap]);
  const value = `${n === null ? "—" : n} / ${cap}`;
  return (
    <div class="reel" role="img" aria-label={`Buffer ${n === null ? "unknown" : n} of ${cap} requests`}>
      <span class="reel-k">buffer</span>
      <span class="reel-gauge" aria-hidden="true">
        <i ref={fill} />
      </span>
      <span class="reel-val num" data-testid="reel-value">
        {value}
      </span>
    </div>
  );
}

export const connLabels: Record<ConnState, { text: string; cls: string }> = {
  connecting: { text: "CONNECTING", cls: "conn conn-stale" },
  live: { text: "LIVE", cls: "conn" },
  paused: { text: "PAUSED", cls: "conn conn-paused" },
  offline: { text: "OFFLINE", cls: "conn conn-off" },
  stale: { text: "STALE", cls: "conn conn-stale" },
  "store-error": { text: "STORE ERROR", cls: "conn conn-err" },
};

/** The connection state, always as a word (NFR-014). */
function ConnTag({ state }: { state: ConnState }) {
  const { text, cls } = connLabels[state];
  return (
    <span class={cls} role="status" aria-label={`Connection: ${text.toLowerCase()}`} data-testid="conn-tag">
      {text}
    </span>
  );
}

function ThemeButton() {
  const t = theme.value;
  return (
    <button
      type="button"
      class="ghost theme-btn"
      data-testid="theme-btn"
      aria-label={`Theme: ${t}. Activate to change.`}
      onClick={() => setTheme(nextTheme(t))}
    >
      <span class="theme-label">Theme: {t}</span>
      <span class="theme-icon" aria-hidden="true">
        ◐
      </span>
    </button>
  );
}
