// @vitest-environment jsdom
// While a run is open, no tick label may reach the "now" label, whatever the
// drawn width and time span; the tick keeps its grid line.
import { cleanup, render } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { StageTimeline } from "./StageTimeline";

// Generous widths of "00:00" and "now" at the timeline's 11px font.
const TICK_WIDTH = 34;
const NOW_WIDTH = 26;
const MINUTE = 60e3;

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

it("keeps every tick label clear of the now label", () => {
  const start = Date.parse("2026-01-01T00:00:00Z");
  const width = vi.spyOn(Element.prototype, "clientWidth", "get");
  vi.useFakeTimers({ toFake: ["Date"] });
  let dropped = 0;
  for (const w of [640, 900, 2400]) {
    width.mockReturnValue(w);
    for (const minutes of [1, 5, 6, 61, 65, 120, 125, 727, 1450, 5 * 1440 + 10]) {
      vi.setSystemTime(start + minutes * MINUTE);
      const run = { stageRunId: 1, harness: "claude-code", command: "/flow", stage: "flow.plan", attempt: 1, startedAt: new Date(start).toISOString() };
      const { container } = render(<StageTimeline stageRuns={[run]} sessionOf={() => ""} />);
      const nowLeft = Number(container.querySelector(".lb-now-label")!.getAttribute("x")) - NOW_WIDTH;
      const labels = [...container.querySelectorAll('text[text-anchor="middle"]')];
      for (const label of labels) expect(Number(label.getAttribute("x")) + TICK_WIDTH / 2, `${minutes} min at ${w}px`).toBeLessThanOrEqual(nowLeft);
      dropped += container.querySelectorAll(".lb-grid").length - labels.length;
      cleanup();
    }
  }
  expect(dropped).toBeGreaterThan(0);
});
