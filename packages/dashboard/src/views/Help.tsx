// The keyboard overlay (prototype component kbd-help; REQ-015 criterion 3): every shortcut, listed
// once, from the one registry in logic/shortcuts.ts. A modal dialog: Esc or Close closes it, and
// focus returns to where it was.

import type { RefObject } from "preact";
import { XIcon } from "../components/XIcon.tsx";
import { SHORTCUTS, type Shortcut } from "../logic/shortcuts.ts";

/** helpRows are the overlay's rows: each shortcut's keys as Help writes them ("j ↓ / k ↑", "Shift S") and what it does. */
export function helpRows(): { id: string; keys: string; description: string }[] {
  return SHORTCUTS.map((s) => ({ id: s.id, keys: s.caps.map((seq) => seq.join(" ")).join(" / "), description: s.description }));
}

function Keys({ caps }: { caps: Shortcut["caps"] }) {
  return (
    <>
      {caps.map((seq, i) => (
        <span key={i}>
          {i > 0 && " / "}
          {seq.map((k, j) => (
            <span key={j}>
              {j > 0 && " "}
              <kbd>{k}</kbd>
            </span>
          ))}
        </span>
      ))}
    </>
  );
}

export function Help({ dialog }: { dialog: RefObject<HTMLDialogElement> }) {
  return (
    <dialog ref={dialog} class="dlg" aria-labelledby="ov-help-h" data-testid="kbd-help">
      <div class="dlg-head">
        <h2 id="ov-help-h">Keyboard</h2>
        <button type="button" class="icon-btn" aria-label="Close" onClick={() => dialog.current?.close()}>
          <XIcon />
        </button>
      </div>
      <p class="dlg-note">
        Same keys as <code class="mono">rewynd tui</code> where they exist. Shortcuts never fire while you type in a field.
      </p>
      <table class="keys">
        <tbody>
          {SHORTCUTS.map((s) => (
            <tr key={s.id}>
              <td>
                <Keys caps={s.caps} />
              </td>
              <td>{s.description}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </dialog>
  );
}
