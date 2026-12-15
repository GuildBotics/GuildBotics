// The pages the server serves `index.html` for besides the App, which the UI
// picks by `location.pathname`, and where entering returns to.

import { resumeSession } from "../api/client";

/** This browser's session: whether it has one, taking up its CSRF value. */
export const SESSION_QUERY = {
  queryKey: ["desktop-session"],
  queryFn: resumeSession,
  retry: false,
  refetchOnWindowFocus: false,
} as const;

/** Where an entry link (`guildbotics open`) lands, with its code in the fragment. */
export const ENTER_PATH = "/enter";

/**
 * `next` when it names a page of this server, which is all entering may open:
 * the server's rule for it, and no control characters, which a browser drops
 * from an address (`/<tab>/evil.example` would open `//evil.example`).
 */
export function samePagePath(next: string | null): string | null {
  // eslint-disable-next-line no-control-regex -- control characters are what it refuses
  return next !== null && /^\/(?![/\\])[^\s#\x00-\x1f\x7f]*$/.test(next) ? next : null;
}
