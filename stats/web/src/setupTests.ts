// Loaded once per test file (vite.config.ts's test.setupFiles): adds the
// jest-dom matchers and unmounts each rendered tree after its test. Without
// vitest's `globals: true`, testing-library's automatic cleanup never fires and
// earlier tests' DOM would stay attached to document.body.
import "@testing-library/jest-dom/vitest";
import { cleanup } from "@testing-library/react";
import { afterEach } from "vitest";

afterEach(() => {
  cleanup();
});
