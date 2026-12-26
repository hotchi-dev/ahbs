import { expect, test } from "bun:test";
import { greet } from "../src/greet.ts";

test("greets", () => {
  expect(greet("x")).toBe("hello, x");
});
