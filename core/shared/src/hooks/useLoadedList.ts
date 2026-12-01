import { useCallback, useEffect, useRef, useState } from "react";

interface LoadedList<T> {
  items: T[];
  loading: boolean;
  error: string | null;
  reload: () => void;
}

// useLoadedList fetches a list on mount and on reload. Only the newest
// request may write state, so a slow answer cannot replace a fresher one,
// and nothing loads once the component has unmounted (a mutation that
// finishes after the user left must not start a refresh). A failed refresh
// keeps the rows already shown and reports the error.
export function useLoadedList<T>(
  load: () => Promise<{ data?: T[] | null }>,
  fallbackError: string,
): LoadedList<T> {
  const empty = { items: [] as T[], loading: true, error: null };
  const [state, setState] = useState<Omit<LoadedList<T>, "reload"> & { load: typeof load }>({ ...empty, load });
  const latest = useRef(0);
  const activeLoad = useRef<typeof load | null>(null);
  // Read through a ref: a translated fallback changes with the language, and that must not refetch.
  const fallback = useRef(fallbackError);
  useEffect(() => {
    fallback.current = fallbackError;
  }, [fallbackError]);

  const reload = useCallback(() => {
    if (activeLoad.current !== load) return;
    const request = ++latest.current;
    setState((current) => ({ load, items: current.load === load ? current.items : [], loading: true, error: null }));
    load().then((response) => {
      if (latest.current !== request) return;
      setState({ load, items: response.data ?? [], loading: false, error: null });
    }).catch((err: unknown) => {
      if (latest.current !== request) return;
      const message = err instanceof Error && err.message ? err.message : fallback.current;
      setState((current) => ({ ...current, loading: false, error: message }));
    });
  }, [load]);

  useEffect(() => {
    activeLoad.current = load;
    reload();
    return () => {
      activeLoad.current = null;
      latest.current++;
    };
  }, [load, reload]);

  const { items, loading, error } = state.load === load ? state : empty;
  return { items, loading, error, reload };
}
