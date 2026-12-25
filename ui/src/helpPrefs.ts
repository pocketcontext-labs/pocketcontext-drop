import { useEffect, useState } from "react";
import { op } from "./dropApi";

export type HelpPrefs = {
  loaded: boolean;
  hiddenHelp: string[];
  /** Incremented whenever the user explicitly resets help tips so open pages re-show banners immediately. */
  resetVersion: number;
};

const helpIdPattern = /^[a-z0-9_.-]{1,64}$/;

function cleanIds(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const item of value) {
    if (typeof item === "string" && helpIdPattern.test(item) && !seen.has(item)) {
      seen.add(item);
      out.push(item);
      if (out.length >= 64) break;
    }
  }
  return out;
}

let state: HelpPrefs = { loaded: false, hiddenHelp: [], resetVersion: 0 };
let loading: Promise<void> | null = null;
const listeners = new Set<() => void>();

function publish(next: HelpPrefs) {
  state = next;
  for (const listener of [...listeners]) listener();
}

/** Seeds preferences from GET /api/drop/me so there is no extra round-trip on boot. */
export function seedHelpPrefs(hiddenHelp?: string[]) {
  loading = Promise.resolve();
  publish({ loaded: true, hiddenHelp: cleanIds(hiddenHelp ?? []), resetVersion: state.resetVersion });
}

export function loadHelpPrefs(): Promise<void> {
  if (state.loaded) return Promise.resolve();
  if (!loading) {
    loading = Promise.resolve()
      .then(() => op<{ hidden_help?: string[] }>("prefs.get"))
      .then((res) => {
        publish({ loaded: true, hiddenHelp: cleanIds(res?.hidden_help), resetVersion: state.resetVersion });
      })
      .catch(() => {
        loading = null;
        publish({ loaded: true, hiddenHelp: state.hiddenHelp, resetVersion: state.resetVersion });
      });
  }
  return loading;
}

export async function setHelpHidden(id: string, hidden: boolean): Promise<void> {
  if (!helpIdPattern.test(id)) return;
  const rest = state.hiddenHelp.filter((x) => x !== id);
  const next = hidden ? [...rest, id] : rest;
  publish({ loaded: true, hiddenHelp: next, resetVersion: state.resetVersion });
  try {
    const res = await op<{ hidden_help?: string[] }>("prefs.set", {
      hidden_help: next,
    });
    if (res && Array.isArray(res.hidden_help)) {
      publish({ loaded: true, hiddenHelp: cleanIds(res.hidden_help), resetVersion: state.resetVersion });
    }
  } catch {
    // Keep optimistic choice in current session if offline/transiently failing.
  }
}

export async function showAllHelp(): Promise<void> {
  const nextReset = state.resetVersion + 1;
  publish({ loaded: true, hiddenHelp: [], resetVersion: nextReset });
  try {
    const res = await op<{ hidden_help?: string[] }>("prefs.set", {
      hidden_help: [],
    });
    if (res && Array.isArray(res.hidden_help)) {
      publish({ loaded: true, hiddenHelp: cleanIds(res.hidden_help), resetVersion: nextReset });
    }
  } catch {
    // Keep optimistic reset in current session.
  }
}

export function isHelpHidden(prefs: HelpPrefs, id: string): boolean {
  return prefs.hiddenHelp.includes(id);
}

export function useHelpPrefs(): HelpPrefs {
  const [, render] = useState(0);
  useEffect(() => {
    const listener = () => render((n) => n + 1);
    listeners.add(listener);
    void loadHelpPrefs();
    return () => {
      listeners.delete(listener);
    };
  }, []);
  return state;
}

export function resetHelpPrefsForTests() {
  state = { loaded: false, hiddenHelp: [], resetVersion: 0 };
  loading = null;
}
