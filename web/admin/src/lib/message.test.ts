import { describe, expect, it } from "vitest";
import { formatMessage } from "./message";

describe("formatMessage", () => {
  it("fills placeholders", () => {
    expect(formatMessage("Hello {name}, order {id}", { name: "Noor", id: 1001 }, "en")).toBe("Hello Noor, order 1001");
    expect(formatMessage("No vars", undefined, "en")).toBe("No vars");
  });

  it("uses English plural forms", () => {
    const s = "{count, plural, one {# product} other {# products}}";
    expect(formatMessage(s, { count: 1 }, "en")).toBe("1 product");
    expect(formatMessage(s, { count: 3 }, "en")).toBe("3 products");
    expect(formatMessage(s, { count: 1234 }, "en")).toBe("1,234 products");
  });

  it("uses all six Arabic plural forms, with Latin digits", () => {
    const s = "{count, plural, zero {لا منتجات} one {منتج واحد} two {منتجان} few {# منتجات} many {# منتجًا} other {# منتج}}";
    expect(formatMessage(s, { count: 0 }, "ar")).toBe("لا منتجات");
    expect(formatMessage(s, { count: 1 }, "ar")).toBe("منتج واحد");
    expect(formatMessage(s, { count: 2 }, "ar")).toBe("منتجان");
    expect(formatMessage(s, { count: 5 }, "ar")).toBe("5 منتجات");
    expect(formatMessage(s, { count: 11 }, "ar")).toBe("11 منتجًا");
    expect(formatMessage(s, { count: 100 }, "ar")).toBe("100 منتج");
  });

  it("prefers exact matches and keeps text around the plural", () => {
    const s = "{name} has {count, plural, =0 {no orders} one {# order} other {# orders}} today";
    expect(formatMessage(s, { name: "Sara", count: 0 }, "en")).toBe("Sara has no orders today");
    expect(formatMessage(s, { name: "Sara", count: 2 }, "en")).toBe("Sara has 2 orders today");
  });
});
