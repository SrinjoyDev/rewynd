// Clear all, in the list bar's actions (prototype action req-clear-all; REQ-050, D-11, REQ-012
// criterion 3): "Clear all (N)", N the buffer count, the quiet danger button. It empties the whole
// buffer, every service's recordings and not only the filtered view, as its description says, with
// no confirmation, as the TUI's c, `rewynd clear` and the MCP clear do. Shift C does the same.
//
// While the clear is on its way it reads "Clearing…" and is disabled; on success the cleared
// onboarding replaces the list and the live region says how many requests went; a refused or failed
// clear leaves the list as it was and gives its reason beside the control. While the core does not
// answer it is disabled, with the reason as its title. The action is state/list.ts clearAll.

import { coreBlocked, count } from "../state/connection.ts";
import { clearAll, clearError, clearing } from "../state/list.ts";

/** The control's accessible description (REQ-050 criterion 2). */
export const CLEAR_DESCRIPTION = "Clears recordings from every service, not only the filtered view. Shortcut Shift+C.";

export function ClearAll() {
  const pending = clearing.value;
  const blocked = coreBlocked.value;
  const error = clearError.value;
  return (
    <>
      <button
        type="button"
        class="btn btn-danger-quiet"
        data-testid="req-clear-all"
        aria-describedby="clear-desc"
        aria-keyshortcuts="Shift+C"
        disabled={pending || blocked !== ""}
        title={blocked || undefined}
        onClick={() => void clearAll()}
      >
        {pending ? (
          "Clearing…"
        ) : (
          <>
            Clear all <span class="num">({count.value ?? 0})</span>
          </>
        )}
      </button>
      <span id="clear-desc" class="sr-only">
        {CLEAR_DESCRIPTION}
      </span>
      {error !== "" && (
        <span class="filter-err" role="alert" data-testid="clear-err">
          {error}
        </span>
      )}
    </>
  );
}
