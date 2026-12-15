// The list's filters (prototype component filter-bar; REQ-013, REQ-014, NFR-009, NFR-014): the
// search box, the status class and kind as segmented native radios, Errors, Slow at an editable
// threshold, the services popover with the any-span rule, Last N and Clear filters. Every control
// is a native input with a label or legend; an invalid threshold or N is marked aria-invalid and
// explained in a role=alert message the field names in aria-describedby, and is never queried.
//
// Also here: the notice naming what the address held that the list ignored (prototype state
// requests-url-notice; REQ-016 criterion 2).

import { Fragment } from "preact";
import { useEffect, useRef } from "preact/hooks";
import { XIcon } from "../components/XIcon.tsx";
import { noticeText, servicesLabel, sortedServices, type Kind, type StatusClass } from "../logic/filtersUrl.ts";
import {
  clearFilters,
  clearSearch,
  drafts,
  fieldErrors,
  filtering,
  filters,
  ignored,
  services,
  setServicesOpen,
  slowThreshold,
  toggleSlow,
  typeLast,
  typeSearch,
  typeSlow,
  updateFilters,
} from "../state/list.ts";

export const SEARCH_ID = "f-search";

/** focusSearch moves focus to the search box (/, a dismissed notice, a removed endpoint, Clear filters). */
export function focusSearch(): void {
  document.getElementById(SEARCH_ID)?.focus();
}

/** The notice for what the address held that the list ignored, named in the address's own words. */
export function AddressNotice() {
  const dropped = ignored.value;
  if (dropped.length === 0) return null;
  const { lead, tail } = noticeText(dropped.length);
  return (
    <div class="banner banner-quiet" role="status" data-testid="url-notice">
      <div class="banner-text">
        {lead}
        {dropped.map((d, i) => (
          <Fragment key={i}>
            {i > 0 && ", "}
            <code class="mono">{d}</code>
          </Fragment>
        ))}
        {tail}
      </div>
      <button
        type="button"
        class="icon-btn"
        aria-label="Dismiss notice"
        data-testid="req-dismiss-notice"
        onClick={() => {
          ignored.value = [];
          focusSearch();
        }}
      >
        <XIcon />
      </button>
    </div>
  );
}

const STATUSES: [StatusClass | null, string][] = [
  [null, "All"],
  ["2xx", "2xx"],
  ["3xx", "3xx"],
  ["4xx", "4xx"],
  ["5xx", "5xx"],
];

const KINDS: [Kind | null, string, string][] = [
  [null, "all", "All kinds"],
  ["http", "http", "HTTP"],
  ["job", "job", "Jobs"],
];

export function FilterBar() {
  const f = filters.value;
  const slowError = fieldErrors.slow.value;
  const lastError = fieldErrors.last.value;
  return (
    <form class="filters" role="search" aria-label="Filter requests" data-testid="filter-bar" onSubmit={(e) => e.preventDefault()}>
      <div class="search">
        <label class="sr-only" for={SEARCH_ID}>
          Search path or request id
        </label>
        <input
          id={SEARCH_ID}
          type="search"
          maxLength={200}
          autocomplete="off"
          spellcheck={false}
          placeholder="Path or id prefix"
          aria-keyshortcuts="/"
          data-testid="req-search"
          value={drafts.q.value}
          onInput={(e) => typeSearch(e.currentTarget.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              // Esc clears the search, runs the list and leaves the box (REQ-014 criterion 4).
              e.preventDefault();
              clearSearch();
              e.currentTarget.blur();
            } else if (e.key === "Enter") {
              typeSearch(e.currentTarget.value, true);
            }
          }}
        />
        <kbd class="search-kbd" aria-hidden="true">
          /
        </kbd>
      </div>

      <fieldset class="seg" data-testid="req-filter-status">
        <legend class="sr-only">Status class</legend>
        {STATUSES.map(([v, label]) => (
          <label key={label}>
            <input type="radio" name="f-status" value={v ?? "all"} checked={f.status === v} onChange={() => updateFilters({ status: v })} />
            <span>{label}</span>
          </label>
        ))}
      </fieldset>

      <fieldset class="seg" data-testid="req-filter-kind">
        <legend class="sr-only">Kind</legend>
        {KINDS.map(([v, value, label]) => (
          <label key={value}>
            <input type="radio" name="f-kind" value={value} checked={f.kind === v} onChange={() => updateFilters({ kind: v })} />
            <span>{label}</span>
          </label>
        ))}
      </fieldset>

      <label class="chk">
        <input id="f-errors" type="checkbox" data-testid="req-filter-errors" checked={f.error} onChange={(e) => updateFilters({ error: e.currentTarget.checked })} />
        <span>Errors</span>
      </label>

      <div class="slow-ctl">
        <label class="chk">
          {/* The name states the threshold, so it is not taken for the 1,000 ms slow flag (REQ-013 criterion 3). */}
          <input
            id="f-slow"
            type="checkbox"
            data-testid="req-filter-slow"
            aria-label={`Slow ≥ ${slowThreshold.value} ms`}
            checked={f.slow !== null}
            onChange={toggleSlow}
          />
          <span>Slow ≥</span>
        </label>
        <label class="sr-only" for="f-slow-ms">
          Slow threshold in milliseconds
        </label>
        <input
          id="f-slow-ms"
          class="num-in mono num"
          type="text"
          inputMode="numeric"
          autocomplete="off"
          data-testid="req-slow-ms"
          aria-describedby="f-slow-err"
          aria-invalid={slowError ? "true" : undefined}
          value={drafts.slow.value}
          onInput={(e) => typeSlow(e.currentTarget.value)}
          onKeyDown={(e) => e.key === "Enter" && typeSlow(e.currentTarget.value, true)}
        />
        <span class="unit">ms</span>
      </div>

      <ServicesPicker chosen={f.services} />

      <div class="last-ctl">
        <label for="f-last">Last</label>
        <input
          id="f-last"
          class="num-in mono num"
          type="text"
          inputMode="numeric"
          autocomplete="off"
          placeholder="all"
          data-testid="req-filter-last"
          aria-describedby="f-last-err"
          aria-invalid={lastError ? "true" : undefined}
          value={drafts.last.value}
          onInput={(e) => typeLast(e.currentTarget.value)}
          onKeyDown={(e) => e.key === "Enter" && typeLast(e.currentTarget.value, true)}
        />
      </div>

      <button
        type="button"
        class="ghost"
        data-testid="req-clear-filters"
        disabled={!filtering.value}
        onClick={() => {
          clearFilters();
          focusSearch();
        }}
      >
        Clear filters
      </button>

      <span class="filter-err" id="f-slow-err" role="alert" data-testid="f-slow-err">
        {slowError}
      </span>
      <span class="filter-err" id="f-last-err" role="alert" data-testid="f-last-err">
        {lastError}
      </span>
    </form>
  );
}

/**
 * The services popover: one checkbox per service the buffer holds, sorted by name, read again while
 * it is open so new services appear. A chosen service the buffer no longer holds stays listed, so it
 * can be unchosen. Esc or a click outside closes it, and focus returns to its summary.
 */
function ServicesPicker({ chosen }: { chosen: readonly string[] }) {
  const details = useRef<HTMLDetailsElement>(null);
  const summary = useRef<HTMLElement>(null);
  const known = services.value;
  const options = sortedServices([...(known ?? []), ...chosen]);

  useEffect(() => {
    const onDown = (e: PointerEvent) => {
      const d = details.current;
      if (!d?.open || d.contains(e.target as Node)) return;
      const hadFocus = d.contains(document.activeElement);
      d.open = false;
      // A click on another control gives that control focus right after this.
      if (hadFocus) summary.current?.focus();
    };
    document.addEventListener("pointerdown", onDown);
    return () => {
      document.removeEventListener("pointerdown", onDown);
      setServicesOpen(false);
    };
  }, []);

  const toggle = (name: string, on: boolean) => {
    const next = on ? [...chosen, name] : chosen.filter((s) => s !== name);
    updateFilters({ services: sortedServices(next) });
  };

  return (
    <details
      class="pick"
      id="f-svc"
      ref={details}
      onToggle={(e) => setServicesOpen(e.currentTarget.open)}
      onKeyDown={(e) => {
        if (e.key === "Escape" && details.current?.open) {
          e.preventDefault();
          e.stopPropagation();
          details.current.open = false;
          summary.current?.focus();
        }
      }}
    >
      <summary ref={summary} data-testid="req-filter-service">
        <span>{servicesLabel(chosen)}</span>
      </summary>
      <div class="pick-pop" role="group" aria-label="Services present in the buffer">
        <p class="pick-note">A request matches when any span of its trace ran in a chosen service.</p>
        {known !== null && options.length === 0 && <p class="pick-note">No services are recorded yet.</p>}
        {options.map((name) => (
          <label class="chk" key={name}>
            <input type="checkbox" value={name} checked={chosen.includes(name)} onChange={(e) => toggle(name, e.currentTarget.checked)} />
            <span class="mono">{name}</span>
          </label>
        ))}
      </div>
    </details>
  );
}
