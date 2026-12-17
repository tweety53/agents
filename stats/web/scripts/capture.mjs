// Screenshots of the live stats SPA for the visual verifier (`.flow/project.md`,
// `## visual verification`). Not a baseline: the PNGs in .captures/ are replaced
// on every run and checked by eye against the ask. Positional arguments are
// ignored (the guard's `<specs>` placeholder); the route list is fixed.
//
// STATS_WEB_URL overrides the app under test (default: the dev stack).
import { mkdir, readdir, rm } from "node:fs/promises";
import { chromium } from "playwright";

const base = (process.env.STATS_WEB_URL ?? "http://127.0.0.1:4173").replace(/\/$/, "");
const outDir = new URL("../.captures/", import.meta.url);

async function main() {
  const res = await fetch(`${base}/api/v1/changes`, { signal: AbortSignal.timeout(10_000) });
  if (!res.ok) throw new Error(`GET /api/v1/changes: HTTP ${res.status}`);
  const { changes } = await res.json();
  if (!Array.isArray(changes) || changes.length === 0) throw new Error("GET /api/v1/changes: no change to open a run page on");
  const { projectKey, name } = changes[0];
  const run = `run/${encodeURIComponent(projectKey)}/${encodeURIComponent(name)}`;
  const routes = [
    ["home", "state-board"],
    ["run-detail", run],
    ["spend-day", "spend?grain=day"],
    ["spend-week", "spend?grain=week"],
    ["spend-model-effort", "spend?grain=week&split=model-effort"],
    ["spend-change", "spend?grain=week&split=change"],
    ["spend-stages", "spend-stages"],
    ["reviewers", "reviewers"],
    ["flow-health", "flow-health"],
  ];

  await rm(outDir, { recursive: true, force: true });
  await mkdir(outDir, { recursive: true });

  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, colorScheme: "light" });
    const problems = [];
    page.on("pageerror", (e) => problems.push(`page error: ${e.message}`));
    page.on("response", (r) => {
      if (r.status() >= 400) problems.push(`HTTP ${r.status()} ${r.url()}`);
    });
    for (const [file, hash] of routes) {
      await page.goto(`${base}/#/${hash}`, { waitUntil: "networkidle", timeout: 30_000 });
      await page.waitForFunction(() => !document.body.innerText.includes("Loading\u2026"), null, { timeout: 30_000 });
      await page.screenshot({ path: new URL(`${file}.png`, outDir).pathname, fullPage: true });
    }
    if (problems.length > 0) throw new Error(problems.join("\n"));
  } finally {
    await browser.close();
  }
  const written = (await readdir(outDir)).filter((f) => f.endsWith(".png"));
  if (written.length !== routes.length) throw new Error(`wrote ${written.length} of ${routes.length} PNGs`);
  console.log(`captured ${written.join(", ")} into stats/web/.captures/`);
}

main().catch((e) => {
  console.error(`capture: ${e.message}`);
  process.exit(1);
});
