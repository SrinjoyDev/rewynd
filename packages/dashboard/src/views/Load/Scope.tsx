// The load view's scope bar, in the shell's toolbar band (prototype screen `load`, actions
// load-scope-service, load-scope-last, load-compare and load-save-baseline; REQ-034, REQ-036,
// REQ-037, REQ-054 criterion 4, NFR-009, NFR-014): the entry services, Last N flows, what the
// figures shown cover, the baseline they are compared with, and Save baseline…, the view's primary
// action. Figures group by the service that served the endpoint (D-08). An invalid N is marked
// aria-invalid and explained in a role=alert message the field names, and the figures shown stay.
//
// Also here: the notice naming what the address held that the scope ignored (REQ-016 criterion 2's
// quiet notice, as the list shows it), and below the bar the warning that the baseline compared
// with covers another scope (state load-scope-mismatch, REQ-037 criterion 4), with the way to align
// them.

import { Fragment } from "preact";
import { useEffect, useRef } from "preact/hooks";
import { WarnIcon } from "../../components/WarnIcon.tsx";
import { XIcon } from "../../components/XIcon.tsx";
import { mismatchText } from "../../logic/baselines.ts";
import { plural } from "../../logic/format.ts";
import { noticeText, sortedServices } from "../../logic/filtersUrl.ts";
import { capacity, coreBlocked } from "../../state/connection.ts";
import { services, setServicesOpen } from "../../state/list.ts";
import {
  baselines,
  baselineScope,
  figures,
  lastDraft,
  lastError,
  nothingRecorded,
  readBaselines,
  scope,
  scopeIgnored,
  scopeSummary,
  selectBaseline,
  selected,
  servicesSummary,
  setScope,
  shownComparison,
  toggleService,
  typeScopeLast,
} from "../../state/load.ts";
import { SaveBaseline } from "./SaveDialog.tsx";

const LAST_ID = "load-last";

export function LoadScopeBar() {
  const sc = scope.value;
  const f = figures.value;
  const error = lastError.value;
  const summary = nothingRecorded.value ? "Nothing recorded" : f === null ? "" : scopeSummary(f);
  return (
    <>
      <ScopeNotice />
      <div class="filters load-scope" role="group" aria-label="Scope of the figures" data-testid="load-scope">
        <span class="scope-label">Scope</span>
        <EntryServices chosen={sc.services} />
        <div class="last-ctl">
          <label for={LAST_ID}>Last</label>
          <input
            id={LAST_ID}
            class="num-in mono num"
            type="text"
            inputMode="numeric"
            autocomplete="off"
            placeholder="all"
            data-testid="load-scope-last"
            aria-describedby="load-last-err"
            aria-invalid={error ? "true" : undefined}
            value={lastDraft.value}
            onInput={(e) => typeScopeLast(e.currentTarget.value)}
            onKeyDown={(e) => e.key === "Enter" && typeScopeLast(e.currentTarget.value, true)}
          />
          <span class="unit">flows</span>
        </div>
        <span class="filter-err" id="load-last-err" role="alert" data-testid="load-last-err">
          {error}
        </span>
        <span class="scope-sum" data-testid="scope-sum">
          {summary}
        </span>
        <span class="spacer" />
        <label class="scope-label" for="load-base">
          Compare with
        </label>
        <CompareWith />
        <SaveBaseline />
      </div>
      <ScopeMismatch />
    </>
  );
}

/**
 * The baseline the figures are compared with: none, or one of the saved baselines, newest first;
 * an unreadable one is listed, disabled. The list is read again when the control takes focus, so a
 * baseline the CLI saved meanwhile is there. Comparing needs the core: while it does not answer,
 * the control is disabled with that reason (REQ-071 criterion 1).
 */
function CompareWith() {
  const list = baselines.value ?? [];
  const sel = selected.value;
  const blocked = coreBlocked.value;
  return (
    <select
      id="load-base"
      class="sel"
      data-testid="load-base"
      disabled={blocked !== ""}
      title={blocked || undefined}
      value={sel ?? ""}
      onFocus={() => void readBaselines()}
      onChange={(e) => selectBaseline(e.currentTarget.value === "" ? null : e.currentTarget.value)}
    >
      <option value="">No baseline</option>
      {list.map((b) => (
        <option key={b.name} value={b.name} disabled={!b.readable}>
          {b.readable ? b.name : `${b.name} (unreadable)`}
        </option>
      ))}
    </select>
  );
}

/**
 * The baseline compared with covers other flows than the figures: both scopes are named, and "Use
 * the baseline's scope" makes the current scope the baseline's, so the comparison is like for like.
 * A baseline over more flows than this buffer holds cannot be matched, and says so.
 */
function ScopeMismatch() {
  const c = shownComparison.value;
  if (c === null || !c.scope_mismatch) return null;
  const cap = capacity.value;
  const target = baselineScope(c.baseline, cap);
  return (
    <div id="load-mismatch" class="banner banner-warn" role="status" data-testid="load-mismatch">
      <WarnIcon />
      <div class="banner-text">{mismatchText(c.baseline.name, c.baseline.scope, c.current_scope)}</div>
      <button
        type="button"
        class="btn btn-sm"
        data-testid="load-match-scope"
        disabled={target === null}
        title={target === null ? `The baseline covers the last ${plural(c.baseline.scope?.last ?? 0, "flow")}; this buffer holds at most ${cap}.` : undefined}
        onClick={() => target !== null && setScope(target)}
      >
        Use the baseline's scope
      </button>
    </div>
  );
}

/** The notice for what the address held that the scope ignored, named in the address's own words. */
function ScopeNotice() {
  const dropped = scopeIgnored.value;
  if (dropped.length === 0) return null;
  const { lead, tail } = noticeText(dropped.length, "the figures");
  return (
    <div class="banner banner-quiet" role="status" data-testid="load-url-notice">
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
        data-testid="load-dismiss-notice"
        onClick={() => {
          scopeIgnored.value = [];
          document.getElementById(LAST_ID)?.focus();
        }}
      >
        <XIcon />
      </button>
    </div>
  );
}

/**
 * The entry services popover: one checkbox per service the buffer holds, sorted by name, read again
 * while it is open. A chosen service the buffer no longer holds stays listed, so it can be unchosen.
 * Esc or a click outside closes it, and focus returns to its summary.
 */
function EntryServices({ chosen }: { chosen: readonly string[] }) {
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
      if (hadFocus) summary.current?.focus();
    };
    document.addEventListener("pointerdown", onDown);
    return () => {
      document.removeEventListener("pointerdown", onDown);
      setServicesOpen(false);
    };
  }, []);

  return (
    <details
      class="pick"
      id="load-svc"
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
      <summary ref={summary} data-testid="load-scope-service">
        <span>{servicesSummary(chosen)}</span>
      </summary>
      <div class="pick-pop" role="group" aria-label="Entry services">
        <p class="pick-note">Figures group by the service that served the endpoint (its entry service).</p>
        {known !== null && options.length === 0 && <p class="pick-note">No services are recorded yet.</p>}
        {options.map((name) => (
          <label class="chk" key={name}>
            <input type="checkbox" value={name} checked={chosen.includes(name)} onChange={(e) => toggleService(name, e.currentTarget.checked)} />
            <span class="mono">{name}</span>
          </label>
        ))}
      </div>
    </details>
  );
}
