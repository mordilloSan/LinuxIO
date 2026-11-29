import { describe, expect, it } from "vitest";

import AppCollapse from "@/components/ui/AppCollapse";
import { fireEvent, render, screen } from "@/test/render";

const SETTLED = "app-collapse__inner--settled";

const collapse = (isOpen: boolean) => (
  <AppCollapse in={isOpen}>
    <button type="button">Card</button>
  </AppCollapse>
);

const card = () => screen.getByRole("button", { name: "Card" });
const inner = () => card().parentElement!;
const outer = () => inner().parentElement!;

describe("AppCollapse", () => {
  it("lets content reach past its edge when it starts open", () => {
    render(collapse(true));

    expect(inner()).toHaveClass(SETTLED);
  });

  it("clips while opening and stops once its own transition ends", () => {
    const { rerender } = render(collapse(false));
    rerender(collapse(true));

    expect(inner()).not.toHaveClass(SETTLED);

    // A card's own hover transition bubbles up and must not count.
    fireEvent.transitionEnd(card());
    expect(inner()).not.toHaveClass(SETTLED);

    fireEvent.transitionEnd(outer());
    expect(inner()).toHaveClass(SETTLED);
  });

  it("clips at once on close and again when reopened part-way", () => {
    const { rerender } = render(collapse(true));

    rerender(collapse(false));
    expect(inner()).not.toHaveClass(SETTLED);

    // Reopened before the close finished: the new opening has to end first.
    rerender(collapse(true));
    expect(inner()).not.toHaveClass(SETTLED);

    fireEvent.transitionEnd(outer());
    expect(inner()).toHaveClass(SETTLED);
  });
});
