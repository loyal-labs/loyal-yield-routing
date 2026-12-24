import { describe, expect, test } from "bun:test";

import { readSecurityUpdateOptIn } from "./dev-gate";

function memoryStorage() {
  const values = new Map<string, string>();
  return {
    getItem: (key: string) => values.get(key) ?? null,
    removeItem: (key: string) => {
      values.delete(key);
    },
    setItem: (key: string, value: string) => {
      values.set(key, value);
    },
  };
}

describe("readSecurityUpdateOptIn", () => {
  test("is off in production by default", () => {
    expect(
      readSecurityUpdateOptIn("prod", { search: "" }, memoryStorage())
    ).toBe(false);
  });

  test("opts this browser in, keeps it, and opts out", () => {
    const storage = memoryStorage();
    expect(
      readSecurityUpdateOptIn("prod", { search: "?securityUpdate=1" }, storage)
    ).toBe(true);
    expect(readSecurityUpdateOptIn("prod", { search: "" }, storage)).toBe(true);
    expect(
      readSecurityUpdateOptIn("prod", { search: "?securityUpdate=0" }, storage)
    ).toBe(false);
    expect(readSecurityUpdateOptIn("prod", { search: "" }, storage)).toBe(
      false
    );
  });

  test("is always on outside production", () => {
    expect(readSecurityUpdateOptIn("local", undefined, undefined)).toBe(true);
    expect(readSecurityUpdateOptIn("dev", undefined, undefined)).toBe(true);
  });

  test("is off when storage is unavailable", () => {
    expect(
      readSecurityUpdateOptIn("prod", { search: "?securityUpdate=1" }, undefined)
    ).toBe(false);
  });
});
