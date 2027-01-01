// No DOM is available in this suite, so the CLI sign-in flows are driven through a minimal hooks
// runtime: state and refs persist between calls to the component function exactly as they persist
// between renders, and a test calls that function again to see the result of a state update.

export interface HookRuntime {
  /** Calls the component with the state it has accumulated so far. */
  render<P, R>(component: (props: P) => R, props: P): R;
  /** Forgets every state and ref, as a fresh mount would. */
  reset(): void;
  /** Replacements for the React hooks the flows use; spread over the real module in vi.mock. */
  hooks: Record<string, unknown>;
}

export function createHookRuntime(): HookRuntime {
  const states: unknown[] = [];
  const refs: { current: unknown }[] = [];
  let cursor = 0;

  function useState<T>(initial: T | (() => T)): [T, (value: T | ((previous: T) => T)) => void] {
    const slot = cursor++;
    if (!(slot in states)) states[slot] = typeof initial === "function" ? (initial as () => T)() : initial;
    const setState = (value: T | ((previous: T) => T)) => {
      states[slot] = typeof value === "function" ? (value as (previous: T) => T)(states[slot] as T) : value;
    };
    return [states[slot] as T, setState];
  }

  function useRef<T>(initial: T): { current: T } {
    const slot = cursor++;
    if (!(slot in refs)) refs[slot] = { current: initial };
    return refs[slot] as { current: T };
  }

  return {
    render: (component, props) => {
      cursor = 0;
      return component(props);
    },
    reset: () => {
      states.length = 0;
      refs.length = 0;
      cursor = 0;
    },
    hooks: {
      useState,
      useRef,
      // The flows pass plain functions and factories, so identity and memoization add nothing here.
      useCallback: <T>(callback: T): T => callback,
      useMemo: <T>(factory: () => T): T => factory(),
    },
  };
}
