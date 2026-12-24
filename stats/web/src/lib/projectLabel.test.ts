// projectLabel strips the `-[0-9a-f]{8}` suffix from a project key. The whole
// risk is the fallback: a key not ending in that exact shape must come back
// unchanged, since the input is whatever the server put in projectKey.
import { describe, expect, it } from "vitest";
import { projectLabel } from "./projectLabel";

describe("projectLabel", () => {
  it("strips the documented 8-hex suffix", () => {
    expect(projectLabel("agents-a740d89c")).toBe("agents");
  });

  it("strips the suffix from a second, differently-shaped key", () => {
    expect(projectLabel("gymie-7c1f238a")).toBe("gymie");
  });

  it("returns a key with no suffix unchanged", () => {
    expect(projectLabel("agents")).toBe("agents");
  });

  it("returns a key with a seven-hex-character tail unchanged", () => {
    expect(projectLabel("repo-a740d89")).toBe("repo-a740d89");
  });

  it("returns a key with a nine-hex-character tail unchanged", () => {
    expect(projectLabel("repo-a740d89c1")).toBe("repo-a740d89c1");
  });

  it("returns a key whose tail is the right length but not hex unchanged", () => {
    expect(projectLabel("repo-zzzzzzzz")).toBe("repo-zzzzzzzz");
  });

  it("returns a key with an uppercase hex tail unchanged, since the derivation produces lowercase hex", () => {
    expect(projectLabel("repo-A740D89C")).toBe("repo-A740D89C");
  });

  it("strips only the trailing suffix from a basename that itself contains hyphens", () => {
    expect(projectLabel("my-repo-a740d89c")).toBe("my-repo");
  });

  it("returns the empty string unchanged rather than throwing", () => {
    expect(projectLabel("")).toBe("");
  });
});
