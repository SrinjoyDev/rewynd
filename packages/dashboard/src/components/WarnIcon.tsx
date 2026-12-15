// The warning triangle of the dashboard's banners (design language v1): the load view's
// scope-mismatch banner and the new-version banner. Decorative: the banner's words carry it.

export function WarnIcon() {
  return (
    <svg class="btn-icon banner-icon" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
      <path d="M8 2.2 14.4 13.4H1.6z" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round" />
      <path d="M8 6.5v3.2M8 11.6v.1" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" />
    </svg>
  );
}
