import { afterEach, describe, expect, it } from "vitest";
import { applyColorScheme, getInitialColorScheme, toggleColorScheme } from "./theme";

afterEach(() => {
  localStorage.clear();
  delete document.documentElement.dataset.colorScheme;
  delete document.documentElement.dataset.theme;
});

describe("theme", () => {
  it("applies light and dark color schemes and persists to localStorage", () => {
    const meta = document.createElement("meta");
    meta.name = "theme-color";
    document.head.appendChild(meta);
    try {
      applyColorScheme("dark");
      expect(document.documentElement.dataset.colorScheme).toBe("dark");
      expect(document.documentElement.dataset.theme).toBe("dark");
      expect(meta.content).toBe("#111518");
      expect(getInitialColorScheme()).toBe("dark");

      toggleColorScheme();
      expect(document.documentElement.dataset.colorScheme).toBe("light");
      expect(meta.content).toBe("#f8f9fa");
      expect(getInitialColorScheme()).toBe("light");
    } finally {
      meta.remove();
    }
  });
});
