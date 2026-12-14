import { describe, it, expect } from "vitest";
import { samePagePath } from "./entryPages";
describe("samePagePath", () => {
  it("keeps only a page of this server", () => {
    expect(samePagePath("/index.html")).toBe("/index.html");
    expect(samePagePath("/commands?client=a%20b")).toBe("/commands?client=a%20b");
    expect(samePagePath(null)).toBeNull();
    expect(samePagePath("")).toBeNull();
    expect(samePagePath("//attacker.example/")).toBeNull();
    expect(samePagePath("/\\attacker.example/")).toBeNull();
    expect(samePagePath("https://attacker.example/")).toBeNull();
  });

  it("refuses what the server refuses, and what a browser drops from an address", () => {
    // `next` arrives decoded from the query; a browser strips tabs, newlines
    // and other control characters, which would leave `//attacker.example`.
    for (const control of ["\t", "\n", "\r", "\x00", "\x1f", "\x7f"]) {
      expect(samePagePath(`/${control}/attacker.example`)).toBeNull();
    }
    expect(samePagePath(new URLSearchParams("next=%09/attacker.example").get("next"))).toBeNull();
    expect(samePagePath("/ /attacker.example")).toBeNull();
    expect(samePagePath("/#/service")).toBeNull();
    expect(samePagePath("index.html")).toBeNull();
  });
});
