// A request's detail at /requests/:id (prototype screen detail; REQ-020 to REQ-022, REQ-024,
// REQ-028, REQ-030, REQ-031, REQ-012 criterion 2, REQ-051 to REQ-054): in the shell's toolbar band,
// the crumbs (back to the list, the address, the j/k hint) and, once the request has left the
// buffer, the eviction banner; in the working area, the side list of the list's rows around this
// request, the detail itself (header with its action row, index, Problems, the sections and the span
// waterfall) and the selected span's attributes. An id the core answers with 404 or 409 shows the
// deep-link page instead (DeepLink.tsx), with only its address in the band.
//
// Keys in a detail (the shortcut registry): j and k step to the next and previous request in the
// list's current filtered order, replacing the address so Esc still returns to the list; Esc
// closes the span's attributes first, then the detail, back to the list with the same row selected;
// o reveals and selects the next outbound call's span, failed calls first; a runs Copy for agent
// (Actions.tsx). The waterfall's own keys are its tree's (Waterfall.tsx).
//
// revealSpan is the one way to a span in the waterfall: Show evidence, the sections' Show in
// waterfall and span links, and o all go through it.
//
// While the core does not answer, or is another build, what was loaded stays, marked stale (team
// rule dashboard-stale-marking-contrast), and it is fetched again once the same core answers.

import { useEffect, useLayoutEffect, useMemo, useRef } from "preact/hooks";
import { useLocation } from "preact-iso/router";
import type { Item, Meta } from "../../api/types.ts";
import { show } from "../../components/Toast.tsx";
import { WarnIcon } from "../../components/WarnIcon.tsx";
import { find as findIn, build, searchTexts, services as servicesOf, type Tree } from "../../logic/spanTree.ts";
import type { Target } from "../../logic/evidence.ts";
import { bind } from "../../logic/shortcuts.ts";
import { coreBlocked, dataStale } from "../../state/connection.ts";
import {
  clearFind,
  clearUpdated,
  closeDetail,
  collapsed,
  detail,
  detailId,
  evicted,
  find,
  flash,
  missing,
  openDetail,
  openGroups,
  sectionElement,
  selectedSpan,
  selectSpan,
  status,
} from "../../state/detail.ts";
import { list, selectedId } from "../../state/list.ts";
import { DeepLink, DeepLinkCrumbs } from "../DeepLink.tsx";
import { selectRow } from "../List.tsx";
import { now } from "../RequestRow.tsx";
import { hostOf, useBackToList } from "../Shell.tsx";
import { Actions } from "./Actions.tsx";
import { AttrPanel } from "./AttrPanel.tsx";
import { Exceptions } from "./Exceptions.tsx";
import { Header } from "./Header.tsx";
import { Logs } from "./Logs.tsx";
import { nextOutbound, Outbound, outboundOrder } from "./Outbound.tsx";
import { Payload } from "./Payload.tsx";
import { Problems } from "./Problems.tsx";
import { Queries } from "./Queries.tsx";
import { Index, sectionCounts } from "./Sections.tsx";
import { SideList } from "./SideList.tsx";
import { revealRow, Waterfall } from "./Waterfall.tsx";

/** The words of the eviction banner (prototype state detail-orders-500-evicted). */
export const EVICTED_BANNER = "What you see stays readable here; Copy JSON and Download HTML need the core's copy, which is gone.";

/** What the o key says when the trace made no outbound call. */
export const NO_OUTBOUND = "No outbound calls in this trace";

/**
 * revealSpan shows a span in the waterfall: it opens every ancestor and the group the span is in
 * (or, given a group's key, shows that group folded: an N+1 group is itself the evidence), lets a
 * find that hides it give way, scrolls it to the centre, focuses and highlights it; with select,
 * it also opens its attributes.
 */
export function revealSpan(tree: Tree, spanId: string, opts: { groupKey?: string; select?: boolean } = {}): void {
  const i = tree.index.get(spanId);
  if (i === undefined) return;
  const opened = new Set(collapsed.peek());
  const groups = new Set(openGroups.peek());
  for (let p = tree.parent[i]!; p >= 0; p = tree.parent[p]!) {
    opened.delete(tree.spans[p]!.span_id);
    const g = tree.group[p];
    if (g) groups.add(g.key);
  }
  const inGroup = tree.group[i];
  if (opts.groupKey === undefined && inGroup) groups.add(inGroup.key);
  collapsed.value = opened;
  openGroups.value = groups;
  // A find that hides the span gives way to it.
  const term = find.peek();
  if (term !== "" && !findIn(tree, searchTexts(tree), term)![i]) clearFind();
  const key = opts.groupKey ?? spanId;
  revealRow({ key, mode: "center", focus: true });
  flash(key);
  if (opts.select) selectSpan(spanId);
}

/**
 * detailMainClass is the class of the shell's working area on a detail: the attributes take a third
 * column while a span is selected; the deep-link page is centred.
 */
export function detailMainClass(): string {
  if (status.value === "missing") return "center-main";
  return status.value === "ready" && selectedSpan.value !== null ? "det-main has-attrs" : "det-main";
}

/** The detail's toolbar band: the crumbs, then the eviction banner once the request has left the buffer; only the address on the deep-link page. */
export function DetailCrumbs({ meta }: { meta: Meta }) {
  const back = useBackToList();
  if (status.value === "missing") return <DeepLinkCrumbs meta={meta} id={detailId.value ?? ""} />;
  const d = detail.value;
  const shown = d?.short_id ?? detailId.value ?? "";
  return (
    <>
      <div class="crumbs" data-testid="det-crumbs">
        <button type="button" class="ghost back" data-testid="det-back" aria-keyshortcuts="Escape" onClick={back}>
          <BackIcon />
          Requests <kbd aria-hidden="true">Esc</kbd>
        </button>
        <span class="crumb-url mono" data-testid="det-crumb-url">
          {hostOf(meta.ui_url)}/requests/{shown}
        </span>
        <span class="crumb-hint">
          <kbd>j</kbd> <kbd>k</kbd> step through requests
        </span>
      </div>
      {evicted.value && (
        <div class="banner banner-warn" role="status" data-testid="det-evicted">
          <WarnIcon />
          <span class="banner-text">
            <strong>This request has been evicted from the buffer.</strong> {EVICTED_BANNER}
          </span>
        </div>
      )}
    </>
  );
}

export function DetailView({ id, meta }: { id: string; meta: Meta }) {
  const { route } = useLocation();
  const scroller = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => openDetail(id), [id]);
  useEffect(
    () => () => {
      closeDetail();
      // Back on the list, the same row is selected, in view and focused.
      const sel = selectedId.peek();
      if (sel !== null) selectRow(sel, "nearest", true);
    },
    [],
  );
  // The header's "14s ago" keeps time.
  useEffect(() => {
    const tick = setInterval(() => (now.value = Date.now()), 1000);
    return () => clearInterval(tick);
  }, []);

  const d = detail.value;
  const st = status.value;
  const tree = useMemo(() => (d ? build(d.request) : null), [d]);
  const svcs = useMemo(() => (d ? servicesOf(d.request) : []), [d]);
  const currentId = d?.request.id ?? null;

  // The address reads /requests/<short id> once the request it names is known (a full id or a longer
  // prefix is shortened); never with the short id of the request shown before it.
  useEffect(() => {
    if (d && id !== d.short_id && d.request.id.startsWith(id.toLowerCase()) && location.pathname === `/requests/${id}`) route(`/requests/${d.short_id}`, true);
  }, [d, id]);
  // The list keeps the request the address names selected, so the list shows it when the detail
  // closes: its row when the list holds it, else the request once it is loaded.
  useLayoutEffect(() => {
    selectedId.value = list.peek().order.find((rid) => rid.startsWith(id.toLowerCase())) ?? null;
  }, [id]);
  useEffect(() => {
    if (currentId !== null && currentId.startsWith(id.toLowerCase())) selectedId.value = currentId;
  }, [currentId, id]);

  const open = (item: Item) => {
    selectedId.value = item.request.id;
    route(`/requests/${item.short_id}`, true);
  };
  // j and k: the next and previous request in the list's current filtered order, from the one the
  // address names now (route() replaces it at once, so keys pressed faster than a detail loads still
  // step one request each).
  useEffect(
    () =>
      bind({
        step: (e) => {
          const s = list.peek();
          const here = decodeURIComponent(location.pathname.slice("/requests/".length)).toLowerCase();
          const at = here === "" ? -1 : s.order.findIndex((rid) => rid.startsWith(here));
          const next = s.order[at < 0 ? (e.key === "j" ? 0 : -1) : at + (e.key === "j" ? 1 : -1)];
          if (next !== undefined) open(s.rows.get(next)!);
        },
      }),
    [route],
  );

  const showEvidence = (t: Target) => {
    if (!tree) return;
    if (t.kind === "detection") {
      const el = document.getElementById(`det-d-${t.index}`) as HTMLDetailsElement | null;
      if (!el) return;
      el.open = true;
      el.scrollIntoView({ block: "center" });
      el.querySelector<HTMLElement>("summary")?.focus({ preventScroll: true });
      flash(`det-d-${t.index}`);
      return;
    }
    if (t.kind === "exception") {
      const el = sectionElement(`exception:${t.exceptionId}`);
      if (el) {
        el.scrollIntoView({ block: "center" });
        el.focus({ preventScroll: true });
        el.classList.add("flash");
        setTimeout(() => el.classList.remove("flash"), 2000);
        return;
      }
      if (t.spanId === null) return;
    }
    revealSpan(tree, t.spanId!, t.kind === "group" ? { groupKey: t.groupKey } : {});
  };
  // Show in waterfall, a log's and an exception's span link: reveal the span and select it.
  const showSpan = (spanId: string) => tree && revealSpan(tree, spanId, { select: true });
  // o: the next outbound call's span, failed calls first, wrapping.
  useEffect(() => {
    if (!d || !tree) return;
    return bind({
      outbound: () => {
        const next = nextOutbound(outboundOrder(d.request.outbound ?? [], tree), selectedSpan.peek());
        if (next === null) show(NO_OUTBOUND);
        else revealSpan(tree, next, { select: true });
      },
    });
  }, [tree]);

  const sel = selectedSpan.value;
  const selSpan = sel !== null && tree ? tree.spans[tree.index.get(sel) ?? -1] : undefined;
  const stale = dataStale.value;
  const counts = d ? sectionCounts(d) : null;
  const multi = svcs.length > 1;
  if (st === "missing") return <DeepLink id={id} problem={missing.value} />;
  return (
    <>
      <SideList currentId={selectedId.value ?? currentId} onOpen={open} />
      <div
        class={`det-scroll${stale ? " is-stale" : ""}`}
        tabIndex={-1}
        ref={scroller}
        data-testid="det-scroll"
        onScroll={(e) => {
          if (e.currentTarget.scrollTop <= 2) clearUpdated();
        }}
      >
        {d === null || tree === null || counts === null ? (
          <p class="det-wait" role="status" data-testid="det-loading">
            {coreBlocked.value && coreBlocked.value !== "Connecting to the core…" ? `${coreBlocked.value}: request ${id} loads once it answers.` : `Loading request ${id}…`}
          </p>
        ) : (
          <>
            <Header d={d} services={svcs} actions={<Actions d={d} meta={meta} />} />
            <Index d={d} services={svcs} scroller={scroller} />
            <Problems d={d} tree={tree} onEvidence={showEvidence} />
            <Exceptions exceptions={d.request.exceptions ?? []} count={counts.exceptions} tree={tree} onSpan={showSpan} />
            <Waterfall r={d.request} tree={tree} multi={multi} scroller={scroller} />
            <Queries queries={d.request.queries ?? []} count={counts.queries} multi={multi} />
            <Outbound calls={d.request.outbound ?? []} count={counts.outbound} multi={multi} tree={tree} onSpan={showSpan} />
            <Logs r={d.request} count={counts.logs} multi={multi} tree={tree} onSpan={showSpan} />
            <Payload r={d.request} side="request" count={counts.request} />
            <Payload r={d.request} side="response" count={counts.response} />
          </>
        )}
      </div>
      {d && selSpan && <AttrPanel r={d.request} s={selSpan} />}
    </>
  );
}

function BackIcon() {
  return (
    <svg class="btn-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path d="M9.5 3.5 5 8l4.5 4.5" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" stroke-linejoin="round" />
    </svg>
  );
}
