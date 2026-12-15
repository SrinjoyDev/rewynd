// The live request list at / (prototype screen `requests`; REQ-010 to REQ-017, NFR-014): in the
// shell's toolbar band, the address notice, the filters and the listbar (the endpoint chip, the
// count, the tape, pause, next error and Clear all); and the list itself: a sticky column header, the
// virtualized grid of rows, "load older", the new-arrivals indicator, the first-load skeleton, the
// filtered-empty state and the polite live region.
//
// The list's filters live in its address (REQ-016): the list reads them from it when it opens and
// when history brings another back, and replaces the address as they change (no new entry); only
// opening a request pushes one.
//
// Keys on this view (bound in the shortcut registry while it is on screen): j/k and the arrows move
// the selection, g/G go to the first and last row, Enter opens the selected row, / goes to the
// search, e to the next error, f cycles the status class, s toggles Slow, p pauses, a opens the
// selected row's agent menu and Shift C clears the buffer.
//
// An empty buffer shows the onboarding instead (REQ-070): the listbar then holds only the count and
// the empty tape, and the filters, pause, next error, the column header and their keys are away
// until the first request. While the core does not answer, or is another build, the rows stay,
// marked stale (REQ-071 criterion 1), and Load older, which needs the core, is disabled.

import { batch } from "@preact/signals";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import type { Item, Meta } from "../api/types.ts";
import { revealRow, VirtualRows } from "../components/VirtualRows.tsx";
import { Tape, TAPE_FLOWS } from "../components/Tape.tsx";
import { XIcon } from "../components/XIcon.tsx";
import { addressSearch, endpointText, hasEndpoint, listPath, nextStatus } from "../logic/filtersUrl.ts";
import { isError, statusText } from "../logic/format.ts";
import { bind, nextErrorIndex, type Handler, type ShortcutId } from "../logic/shortcuts.ts";
import { connection, coreBlocked, count, dataStale, livePaused } from "../state/connection.ts";
import {
  addressRead,
  announce,
  atCap,
  atTop,
  canLoadOlder,
  clearAll,
  clearedBuffer,
  clearFilters,
  detailFromList,
  filtering,
  filters,
  list,
  listOnScreen,
  liveMessage,
  loadOlder,
  matcher,
  openAddress,
  pendingNew,
  savedScroll,
  selectedId,
  showNew,
  showOnboarding,
  tape,
  toggleSlow,
  togglePause,
  updateFilters,
} from "../state/list.ts";
import { openAgentMenu } from "./AgentMenu.tsx";
import { ClearAll } from "./ClearAll.tsx";
import { AddressNotice, FilterBar, focusSearch } from "./FilterBar.tsx";
import { FilteredEmpty } from "./FilteredEmpty.tsx";
import { Onboarding } from "./Onboarding.tsx";
import { now, RequestRow, ROW_HEIGHT } from "./RequestRow.tsx";
import { hostOf } from "./Shell.tsx";

/** Where the selection should go next, and whether the row should take focus. */
type Reveal = { id: string; mode: "nearest" | "center" | "top"; focus: boolean };
let reveal: Reveal | null = null;
const revealListeners = new Set<() => void>();

/** selectRow selects a request and scrolls the list to it; from the keyboard it also takes focus. */
export function selectRow(id: string, mode: Reveal["mode"], focus: boolean): void {
  selectedId.value = id;
  reveal = { id, mode, focus };
  for (const f of revealListeners) f();
}

/**
 * nextError is e and the Next error control (REQ-015 criterion 1, the TUI's e): the next row below
 * the selected one with an error or a status of 500 or above, wrapping round, selected, centred and
 * focused, and announced; with none among the rows, nothing moves and "No errors in view" is said.
 */
export function nextError(): void {
  const s = list.peek();
  const sel = selectedId.peek();
  const at = nextErrorIndex(s.order.length, (i) => isError(s.rows.get(s.order[i]!)!.request), sel === null ? -1 : s.order.indexOf(sel));
  if (at < 0) {
    announce("No errors in view");
    return;
  }
  const r = s.rows.get(s.order[at]!)!.request;
  selectRow(r.id, "center", true);
  announce(`Error: ${r.method} ${r.path} ${statusText(r)}`);
}

/** The Requests view's toolbar band: the address notice, the filters and the listbar. */
export function ListBar() {
  const s = list.value;
  const f = filters.value;
  const n = count.value;
  const paused = livePaused.value;
  const held = pendingNew.value;
  const filtered = filtering.value;
  // While a filter is on, the tape draws the newest flows unfiltered and fades those outside it.
  const t = tape.value ?? s;
  const items = t.order.slice(0, TAPE_FLOWS).map((id) => t.rows.get(id)!);
  const matches = useMemo(() => (filtered ? matcher(s) : undefined), [filtered, s]);
  const recorded = n === null ? "—" : n;
  if (showOnboarding.value) {
    // Nothing recorded: the count and the empty tape, waiting at its start (prototype onboarding-first-run).
    return (
      <>
        <AddressNotice />
        <div class="listbar" data-testid="listbar">
          <span class="count num" data-testid="list-count">
            <strong>{recorded}</strong> recorded
          </span>
          <div class="tape tape-empty" role="img" aria-label="Empty tape — waiting for the first request" data-testid="tape">
            <span class="playhead" aria-hidden="true" />
          </div>
        </div>
      </>
    );
  }
  return (
    <>
      <AddressNotice />
      <FilterBar />
      <div class={dataStale.value ? "listbar is-stale" : "listbar"} data-testid="listbar">
        {hasEndpoint(f) && (
          <span class="chip-filter" data-testid="endpoint-chip">
            <span>Endpoint</span>
            <strong class="mono" title={endpointText(f)}>
              {endpointText(f)}
            </strong>
            <button
              type="button"
              class="icon-btn"
              aria-label="Remove endpoint filter"
              data-testid="req-remove-endpoint"
              onClick={() => {
                updateFilters({ method: null, route: null, entryService: null });
                focusSearch();
              }}
            >
              <XIcon />
            </button>
          </span>
        )}
        <span class="count num" data-testid="list-count">
          {filtered ? (
            <>
              Showing <strong>{`${s.order.length}${s.hasOlder ? "+" : ""}`}</strong> of {recorded} recorded
            </>
          ) : (
            <>
              <strong>{recorded}</strong> recorded
            </>
          )}
        </span>
        <Tape
          items={items}
          selectedId={selectedId.value}
          fresh={t.fresh}
          matches={matches}
          onPick={(id) => s.rows.has(id) && selectRow(id, "center", false)}
        />
        <div class="listbar-actions">
          <button
            type="button"
            class="btn"
            id="req-pause"
            data-testid="req-pause"
            aria-pressed={paused}
            aria-keyshortcuts="p"
            onClick={togglePause}
          >
            {paused ? <PlayIcon /> : <PauseIcon />}
            {paused ? (held > 0 ? `Resume live · ${held} new` : "Resume live") : "Pause live"}
          </button>
          <button type="button" class="btn" data-testid="req-next-error" aria-keyshortcuts="e" onClick={nextError}>
            <kbd aria-hidden="true">e</kbd> Next error
          </button>
          <ClearAll />
        </div>
      </div>
    </>
  );
}

function PauseIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <rect x="3.5" y="3" width="3" height="10" rx="1" fill="currentColor" />
      <rect x="9.5" y="3" width="3" height="10" rx="1" fill="currentColor" />
    </svg>
  );
}

function PlayIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path d="M4.5 3.2v9.6a.6.6 0 0 0 .9.5l7.6-4.8a.6.6 0 0 0 0-1L5.4 2.7a.6.6 0 0 0-.9.5z" fill="currentColor" />
    </svg>
  );
}

/** The list view at /. */
export function RequestsView({ meta }: { meta: Meta }) {
  const scroller = useRef<HTMLDivElement>(null);
  const { url, route } = useLocation();
  const s = list.value;
  const f = filters.value;
  const read = addressRead.value;
  const selected = selectedId.value;
  const selectedIndex = selected === null ? -1 : s.order.indexOf(selected);

  // The address holds the filters (REQ-016): read it when the list opens and when history brings
  // back another entry, and write the filters back in place (the router's replace is
  // history.replaceState). The router's own echo of a write is never read back: it can arrive after
  // a newer change, and reading it would undo that change.
  useLayoutEffect(() => {
    const readAddress = () => {
      if (location.pathname !== "/") return;
      if (!addressRead.peek() || location.search !== addressSearch(filters.peek())) void openAddress(location.search);
    };
    readAddress();
    addEventListener("popstate", readAddress);
    return () => removeEventListener("popstate", readAddress);
  }, []);
  useEffect(() => {
    const want = listPath(f);
    if (read && url !== want) route(want, true);
  }, [f, read]);

  // New filters show their rows from the top.
  const shownFilters = useRef(s.filters);
  useLayoutEffect(() => {
    if (shownFilters.current === s.filters) return;
    shownFilters.current = s.filters;
    savedScroll.top = 0;
    if (scroller.current) scroller.current.scrollTop = 0;
    atTop.value = true;
  }, [s.filters]);

  // On screen: tick the clock for relative times, and come back to where the list was. Requests
  // that arrived while a detail was open stay behind the indicator until it is used or the list
  // is scrolled back to its top (REQ-010 criterion 4).
  useLayoutEffect(() => {
    batch(() => {
      atTop.value = savedScroll.top <= 2 && pendingNew.peek() === 0;
      listOnScreen.value = true;
    });
    if (scroller.current) scroller.current.scrollTop = savedScroll.top;
    const tick = setInterval(() => (now.value = Date.now()), 1000);
    return () => {
      clearInterval(tick);
      listOnScreen.value = false;
    };
  }, []);

  const open = useCallback(
    (item: Item) => {
      selectedId.value = item.request.id;
      if (scroller.current) savedScroll.top = scroller.current.scrollTop;
      detailFromList.value = true;
      route(`/requests/${item.short_id}`);
    },
    [route],
  );
  useEffect(() => void (detailFromList.value = false), []);

  const onAtTop = useCallback((top: boolean) => {
    atTop.value = top;
    if (scroller.current) savedScroll.top = scroller.current.scrollTop;
  }, []);

  // A selection made by key or tick scrolls its row into view, and takes focus when asked.
  useEffect(() => {
    const go = () => {
      const r = reveal;
      const el = scroller.current;
      if (!r || !el) return;
      reveal = null;
      const at = list.peek().order.indexOf(r.id);
      if (at < 0) return;
      revealRow(el, at, ROW_HEIGHT, r.mode);
      if (r.focus) {
        requestAnimationFrame(() => el.querySelector<HTMLElement>(`[data-id="${r.id}"] .req`)?.focus({ preventScroll: true }));
      }
    };
    revealListeners.add(go);
    go();
    return () => void revealListeners.delete(go);
  }, []);

  useListKeys(open);

  // Near the end of the rows, the next page loads by itself until the page holds MAX_ROWS.
  const foot = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = foot.current;
    if (!el || !scroller.current) return;
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting) && !atCap.peek()) void loadOlder();
    }, { root: scroller.current, rootMargin: "320px 0px" });
    io.observe(el);
    return () => io.disconnect();
  }, [s.order.length > 0]);

  const showHeld = () => {
    showNew();
    const el = scroller.current;
    if (el) el.scrollTop = 0;
    atTop.value = true; // already at the top, the scroll above fires no event
    const first = list.peek().order[0];
    if (first) selectRow(first, "top", true);
  };

  const connecting = connection.value === "connecting";
  const loading = s.order.length === 0 && (connecting || s.needsFirstPage);
  const empty = !loading && s.order.length === 0;
  const onboarding = showOnboarding.value;
  const held = pendingNew.value;
  const message = liveMessage.value;
  const recorded = count.value ?? 0;
  const blocked = coreBlocked.value;
  const cls = `list-main${onboarding ? " onb-main" : ""}${dataStale.value ? " is-stale" : ""}`;

  return (
    <div class={cls} ref={scroller} data-testid="list-main">
      {loading ? (
        <div class="skeleton" role="status" aria-busy="true" aria-label="Connecting to the rewynd core" data-testid="skeleton">
          {Array.from({ length: 8 }, (_, i) => (
            <div key={i} class="sk-row" />
          ))}
          <p class="sk-note">Connecting to the rewynd core on {hostOf(meta.ui_url)}…</p>
        </div>
      ) : onboarding ? (
        <Onboarding meta={meta} cleared={clearedBuffer.value} />
      ) : empty ? (
        <FilteredEmpty
          recorded={recorded}
          onClear={() => {
            clearFilters();
            focusSearch();
          }}
        />
      ) : (
        <>
          <div class="cols" aria-hidden="true">
            <span>id</span>
            <span>request</span>
            <span class="r">status</span>
            <span class="r">duration</span>
            <span>service</span>
            <span>q · out · log · exc</span>
            <span>flags</span>
            <span class="r">started</span>
          </div>
          <VirtualRows
            scroller={scroller}
            keys={s.order}
            rowHeight={ROW_HEIGHT}
            label="Recorded requests, newest first"
            pin={selectedIndex >= 0 ? selectedIndex : undefined}
            onAtTop={onAtTop}
            renderRow={(i) => {
              const id = s.order[i]!;
              return (
                <RequestRow
                  key={id}
                  item={s.rows.get(id)!}
                  index={i}
                  selected={i === selectedIndex}
                  tabbable={selectedIndex >= 0 ? i === selectedIndex : i === 0}
                  fresh={s.fresh.has(id)}
                  onOpen={open}
                />
              );
            }}
          />
          <div class="list-foot" ref={foot}>
            {canLoadOlder.value && (
              <button type="button" class="btn" data-testid="load-older" disabled={blocked !== ""} title={blocked || undefined} onClick={() => void loadOlder()}>
                Load older
              </button>
            )}
          </div>
          {held > 0 && !livePaused.value && (
            <button type="button" class="new-pill" data-testid="new-pill" onClick={showHeld}>
              <span class="num">{held}</span> new {held === 1 ? "request" : "requests"} ↑
            </button>
          )}
        </>
      )}
      <div class="sr-only" aria-live="polite" data-testid="live-region">
        {message && <span key={message.seq}>{message.text}</span>}
      </div>
    </div>
  );
}

/**
 * The list's keys (REQ-014 criterion 4, REQ-015, REQ-010 criterion 5), bound while the list is on
 * screen. While the onboarding stands in for an empty list, they leave their keys alone, as the
 * controls they mirror are away.
 */
function useListKeys(open: (item: Item) => void): void {
  useEffect(() => {
    const at = () => {
      const sel = selectedId.peek();
      return sel === null ? -1 : list.peek().order.indexOf(sel);
    };
    const move = (to: number) => {
      const order = list.peek().order;
      const id = order[Math.max(0, Math.min(order.length - 1, to))];
      if (id) selectRow(id, "nearest", true);
    };
    const keys: Partial<Record<ShortcutId, Handler>> = {
      move: (e) => move(e.key === "j" || e.key === "ArrowDown" ? at() + 1 : at() < 0 ? 0 : at() - 1),
      ends: (e) => move(e.key === "g" ? 0 : list.peek().order.length - 1),
      open: (e) => {
        // Enter opens the selected row, also from a row's own button that still has focus from before
        // the selection moved (e, j/k, the arrows and g/G move focus a frame later). On any other
        // button, such as a row's agent button, Enter is that button's own click.
        const i = at();
        if (i < 0 || (e.target instanceof HTMLButtonElement && !e.target.classList.contains("req"))) return false;
        const s = list.peek();
        open(s.rows.get(s.order[i]!)!);
      },
      search: focusSearch,
      "next-error": nextError,
      status: () => updateFilters({ status: nextStatus(filters.peek().status) }),
      slow: toggleSlow,
      pause: togglePause,
      // a: the selected row's agent menu; with nothing selected the key is left alone.
      agent: () => {
        const sel = selectedId.peek();
        const item = sel === null ? undefined : list.peek().rows.get(sel);
        if (!item) return false;
        openAgentMenu(item);
      },
      clear: () => void clearAll(),
    };
    const bound: Partial<Record<ShortcutId, Handler>> = {};
    for (const [id, h] of Object.entries(keys) as [ShortcutId, Handler][]) bound[id] = (e) => (showOnboarding.peek() ? false : h(e));
    return bind(bound);
  }, [open]);
}
