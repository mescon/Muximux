// history.state value Muximux puts on every history entry it creates, so a
// later hashchange can tell Back/Forward (tagged) from a link click (untagged).
export const NAV_STATE = { muximux: true } as const;

export function isMuximuxEntry(state: unknown): boolean {
  return typeof state === 'object' && state !== null && (state as { muximux?: unknown }).muximux === true;
}

// Tag for the #settings or #logs entry Muximux pushed on top of one of its
// own entries. Closing Settings or Logs from such an entry steps back to
// the entry below instead of adding a new one, so Back does not reopen it.
export const OVERLAY_STATE = { muximux: true, overlay: true } as const;

export function isOverlayEntry(state: unknown): boolean {
  return isMuximuxEntry(state) && (state as { overlay?: unknown }).overlay === true;
}
