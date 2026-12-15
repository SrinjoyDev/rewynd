// The saved baselines (prototype component baseline-picker; REQ-037 criteria 5 and 6, REQ-038,
// NFR-014): every snapshot file in snapshots/, newest first, with when it was saved (or its file
// last changed) and the scope it covers. Activating a readable one's name compares the figures
// with it, as the Compare with select does. A file the CLI saved under a name the dashboard does
// not write is comparable but read-only; a file that is no snapshot is listed as unreadable, with
// comparison disabled. The others can be deleted, after confirming. Comparing and deleting need the
// core: while it does not answer, both are disabled with that reason (REQ-071 criterion 1).

import { useEffect, useRef, useState } from "preact/hooks";
import { XIcon } from "../../components/XIcon.tsx";
import { baseMeta, savedAt } from "../../logic/baselines.ts";
import { localTime } from "../../logic/format.ts";
import { coreBlocked } from "../../state/connection.ts";
import { baselines, baselinesError, selectBaseline, selected } from "../../state/load.ts";
import { DeleteDialog } from "./DeleteDialog.tsx";

/** How often the "saved 16 min ago" times are written again. */
const TICK_MS = 30_000;

export function Baselines() {
  const list = baselines.value;
  const failed = baselinesError.value;
  const sel = selected.value;
  const blocked = coreBlocked.value;
  const heading = useRef<HTMLHeadingElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  const [target, setTarget] = useState<string | null>(null);
  const [now, setNow] = useState(Date.now);

  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), TICK_MS);
    return () => clearInterval(id);
  }, []);

  const closed = (deleted: boolean) => {
    setTarget(null);
    // The deleted row's button is gone: focus stays in the list, on its heading.
    if (deleted) heading.current?.focus();
    else if (opener.current?.isConnected) opener.current.focus();
  };

  return (
    <section class="bases" aria-labelledby="h-bases" data-testid="load-baselines">
      <div class="sec-head">
        <h2 class="sec-h" id="h-bases" tabIndex={-1} ref={heading}>
          Baselines
        </h2>
      </div>
      {list === null ? (
        <p class="sec-note" role="status">
          {failed ? `The baselines could not be read: ${failed}` : "Reading the baselines…"}
        </p>
      ) : list.length === 0 ? (
        <p class="sec-note" data-testid="bases-empty">
          No baselines yet. Save one before a change, then compare after it.
        </p>
      ) : (
        <ul class="base-list">
          {list.map((b) => {
            const at = savedAt(b);
            const cls = `base${b.name === sel ? " is-active" : ""}${b.readable ? "" : " is-bad"}`;
            return (
              <li class={cls} key={b.name} data-testid="base-row">
                {b.readable ? (
                  <button
                    type="button"
                    class="base-name"
                    title={blocked || `Compare with ${b.name}`}
                    disabled={blocked !== ""}
                    aria-current={b.name === sel ? "true" : undefined}
                    onClick={() => selectBaseline(b.name)}
                  >
                    {b.name}.json
                  </button>
                ) : (
                  <span class="base-name">{b.name}.json</span>
                )}
                <span class="base-meta" title={b.readable && at !== null ? localTime(at) : undefined}>
                  {baseMeta(b, now)}
                </span>
                <span class="base-acts">
                  {b.writable ? (
                    <button
                      type="button"
                      class="icon-btn"
                      aria-label={`Delete baseline ${b.name}`}
                      title={blocked || undefined}
                      disabled={blocked !== ""}
                      data-testid="base-delete"
                      onClick={(e) => {
                        opener.current = e.currentTarget;
                        setTarget(b.name);
                      }}
                    >
                      <XIcon />
                    </button>
                  ) : (
                    b.readable && (
                      <span class="ro" title="Saved by the CLI under a name the dashboard does not write; comparable, not overwritable here">
                        read-only
                      </span>
                    )
                  )}
                </span>
              </li>
            );
          })}
        </ul>
      )}
      <p class="sec-note">
        Shared with <code class="mono">rewynd stats --save &lt;name&gt;</code> and <code class="mono">--baseline &lt;name&gt;</code>. Saved baselines hold figures only — no
        payloads — and survive Clear all.
      </p>
      <DeleteDialog name={target} onClose={closed} />
    </section>
  );
}
