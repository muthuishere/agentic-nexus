import { useCallback, useEffect, useRef, useState } from "react";

import { NexusAbortError, NexusError } from "@agentic-nexus/client";

export interface AsyncState<T> {
  data: T | undefined;
  error: NexusError | undefined;
  loading: boolean;
  /** Re-runs the request. */
  reload: () => void;
}

/**
 * useAsync runs a platform call, cancels it when the component unmounts or the
 * dependencies change, and keeps the typed error rather than a string — so a page
 * can react to `insufficient_scope` differently from `not_configured`.
 */
export function useAsync<T>(fn: (signal: AbortSignal) => Promise<T>, deps: unknown[]): AsyncState<T> {
  const [data, setData] = useState<T | undefined>(undefined);
  const [error, setError] = useState<NexusError | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [nonce, setNonce] = useState(0);
  const fnRef = useRef(fn);
  fnRef.current = fn;

  useEffect(() => {
    const ac = new AbortController();
    let live = true;
    setLoading(true);
    setError(undefined);
    fnRef
      .current(ac.signal)
      .then((v) => {
        if (!live) return;
        setData(v);
        setLoading(false);
      })
      .catch((err: unknown) => {
        if (!live || err instanceof NexusAbortError) return;
        setError(err instanceof NexusError ? err : undefined);
        setLoading(false);
      });
    return () => {
      live = false;
      ac.abort();
    };
    // `deps` is the caller's dependency list, spread on purpose: `fn` itself is
    // held in a ref so a new closure on every render does not re-fire the request.
  }, [...deps, nonce]);

  const reload = useCallback(() => setNonce((n) => n + 1), []);
  return { data, error, loading, reload };
}

/** usePoll re-runs `reload` on an interval while `enabled`. */
export function usePoll(reload: () => void, intervalMs: number, enabled = true): void {
  useEffect(() => {
    if (!enabled || intervalMs <= 0) return;
    const t = window.setInterval(reload, intervalMs);
    return () => window.clearInterval(t);
  }, [reload, intervalMs, enabled]);
}
