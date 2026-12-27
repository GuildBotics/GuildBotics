import { useCallback, useLayoutEffect, useState } from "react";

export function readStored(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

export function writeStored(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value);
  } catch {
    // Remembering is a convenience.
  }
}

export function takeStored(key: string): string | null {
  try {
    const value = window.localStorage.getItem(key);
    window.localStorage.removeItem(key);
    return value;
  } catch {
    return null;
  }
}

const holders = new Set<(key: string, value: string) => void>();

/**
 * A value kept in this browser under `key`, and the setter that keeps it (stable while `key` is).
 * Every use of the key on this page has the same value.
 */
export function useStored(key: string): [string | null, (value: string) => void] {
  const [value, setValue] = useState(() => readStored(key));
  // Before any passive effect, which may already keep a value.
  useLayoutEffect(() => {
    const hold = (kept: string, next: string) => {
      if (kept === key) setValue(next);
    };
    holders.add(hold);
    return () => void holders.delete(hold);
  }, [key]);
  const keep = useCallback(
    (next: string) => {
      writeStored(key, next);
      for (const hold of holders) hold(key, next);
    },
    [key],
  );
  return [value, keep];
}
