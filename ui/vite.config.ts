import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import { fileURLToPath } from "node:url";
import { readFileSync } from "node:fs";
import { Marked } from "marked";

const safeName = (name: string) =>
  name.replace(/\.[cm]?js$/, "").replace(/[^A-Za-z0-9_-]+/g, "-") || "chunk";

// Compile only the reviewed, versioned documents from the release source.
// Strip any raw HTML blocks/inlines as defense in depth before dangerouslySetInnerHTML.
const legalMarked = new Marked({ renderer: { html: () => "" } });
const legalDocuments = Object.fromEntries(
  ["2026-11-26", "2026-11-26-waitlist", "2026-12-05"].flatMap((version) =>
    ["terms", "privacy"].map((name) => {
      const path = new URL(
        `../docs/legal/${version}/${name}.md`,
        import.meta.url,
      );
      return [
        `#/legal/${version}/${name}`,
        legalMarked.parse(readFileSync(path, "utf8"), { async: false }),
      ];
    }),
  ),
);
export default defineConfig({
  define: { __DROP_LEGAL_DOCUMENTS__: JSON.stringify(legalDocuments) },
  plugins: [
    react(),
    tailwindcss(),
    {
      name: "drop-mobile-safari-hmr",
      apply: "serve",
      transform(code, id) {
        if (!id.endsWith("/vite/dist/client/client.mjs")) return;
        // Keep Vite's CSS and module helpers, but skip the HMR connection.
        const connect = "transport.connect(createHMRHandler(handleMessage));";
        if (!code.includes(connect)) this.error("Check the Vite HMR client after upgrading Vite.");
        return code.replace(connect, `
          const ua = navigator.userAgent;
          const appleMobile = /iPhone|iPad|iPod/.test(ua) ||
            (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
          const mobileSafari = appleMobile && /Version\\/.*Safari\\//.test(ua) &&
            !/CriOS|FxiOS|EdgiOS|OPiOS/.test(ua);
          if (!mobileSafari) ${connect}
        `);
      },
    },
  ],
  build: {
    rolldownOptions: {
      output: {
        chunkFileNames: (chunk) => `assets/${safeName(chunk.name)}-[hash].js`,
        assetFileNames: "assets/[name]-[hash][extname]",
      },
    },
  },
  server: {
    host: "127.0.0.1",
    port: 5173,
    strictPort: true,
    cors: false,
    fs: { strict: true, allow: [fileURLToPath(new URL(".", import.meta.url))] },
    // The browser reaches Vite only through the Drop origin, so the
    // hot-reload WebSocket uses that port (also through a same-port forward).
    ws: {
      path: "/__ui_hmr",
      clientPort: Number(process.env.DROP_DEV_PORT || 8100),
    },
  },
  test: {
    include: ["src/**/*.test.{ts,tsx}"],
    environment: "jsdom",
    setupFiles: ["./src/test-setup.ts"],
  },
});
