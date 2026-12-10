import { useEffect, useState } from "react";

export type ColorScheme = "light" | "dark";

const COLOR_SCHEME_KEY = "pocketcontext.drop.color-scheme";
const listeners = new Set<(scheme: ColorScheme) => void>();

export function getInitialColorScheme(): ColorScheme {
  if (typeof window === "undefined") return "light";
  try {
    const saved = window.localStorage.getItem(COLOR_SCHEME_KEY);
    if (saved === "dark" || saved === "light") return saved;
  } catch {
    // ignore private storage restrictions
  }
  return window.matchMedia?.("(prefers-color-scheme: dark)").matches
    ? "dark"
    : "light";
}

let currentScheme: ColorScheme = getInitialColorScheme();

export function applyColorScheme(scheme: ColorScheme): void {
  currentScheme = scheme;
  if (typeof document !== "undefined") {
    document.documentElement.dataset.colorScheme = scheme;
    document.documentElement.dataset.theme = scheme;
    const meta = document.querySelector<HTMLMetaElement>(
      'meta[name="theme-color"]',
    );
    if (meta) {
      meta.content = scheme === "dark" ? "#111518" : "#f8f9fa";
    }
  }
  try {
    window.localStorage.setItem(COLOR_SCHEME_KEY, scheme);
  } catch {
    // ignore private storage restrictions
  }
  for (const listener of listeners) listener(scheme);
}

export function setColorScheme(scheme: ColorScheme): void {
  applyColorScheme(scheme);
}

export function toggleColorScheme(): void {
  applyColorScheme(currentScheme === "light" ? "dark" : "light");
}

export function useColorScheme(): [ColorScheme, (next: ColorScheme) => void] {
  const [scheme, setSchemeState] = useState<ColorScheme>(() => currentScheme);

  useEffect(() => {
    applyColorScheme(currentScheme);
    const onChange = (next: ColorScheme) => setSchemeState(next);
    listeners.add(onChange);
    return () => {
      listeners.delete(onChange);
    };
  }, []);

  return [scheme, applyColorScheme];
}
