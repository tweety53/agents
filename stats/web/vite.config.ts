import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// The build goes to internal/web/dist, not stats/web/dist: a go:embed pattern
// cannot climb above its own directory, so stats/internal/web/embed.go needs
// the build beside it. Until `vite build` has run, that package does not
// compile, rather than serving an empty page at runtime.
export default defineConfig({
  plugins: [react()],
  build: {
    outDir: "../internal/web/dist",
    emptyOutDir: true,
  },
  // Component tests render real DOM via @testing-library/react.
  test: {
    // The default `forks` pool spawns one process per CPU; a killed parent
    // (Bash timeout, stopped agent) orphans them to PID 1, ~2.5 GB held.
    // Threads die with the parent; two cap the footprint.
    pool: "threads",
    maxWorkers: 2,
    // A test of plain functions needs no DOM, and building one per file took
    // longer than the tests themselves. A file that renders asks for it with
    // `// @vitest-environment jsdom`; one that forgets fails on `document`.
    environment: "node",
    setupFiles: ["./src/setupTests.ts"],
  },
});
