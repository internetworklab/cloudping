"use client";

import { useCallback, useRef } from "react";

/**
 * One submission at a time. The flag flips synchronously, so a second click in the same tick is
 * dropped before React can re-render the button into its busy state.
 */
export function useSubmitGuard() {
  const inFlight = useRef(false);
  const begin = useCallback(() => {
    if (inFlight.current) return false;
    inFlight.current = true;
    return true;
  }, []);
  const end = useCallback(() => {
    inFlight.current = false;
  }, []);
  return { begin, end };
}
