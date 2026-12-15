// What the list says when its filters hide every buffered request (prototype state
// requests-filtered-empty, component empty-state; REQ-017): how many are recorded, and Clear
// filters. It is never the empty buffer's onboarding, which only an empty buffer shows.

export function FilteredEmpty({ recorded, onClear }: { recorded: number; onClear: () => void }) {
  return (
    <div class="empty" data-testid="filtered-empty">
      <div class="empty-tape" aria-hidden="true" />
      <h2 class="empty-title">
        No requests match these filters — <span class="num">{recorded}</span> recorded
      </h2>
      <p class="empty-body">The buffer is not empty: everything recorded is hidden by the filters above.</p>
      <button type="button" class="btn btn-primary" data-testid="empty-clear-filters" onClick={onClear}>
        Clear filters
      </button>
    </div>
  );
}
