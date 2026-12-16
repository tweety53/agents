import { expect, it } from "vitest";
import { stageLabel } from "./stageLabel";

it("names a stage in plain words", () => {
  expect(stageLabel("flow.implement")).toBe("Implementing");
});
