import { useSyncExternalStore } from "react";

const subscribe = () => () => {};

/** false on the server and during hydration, true on every render afterwards. */
export function useHydrated(): boolean {
  return useSyncExternalStore(subscribe, () => true, () => false);
}

