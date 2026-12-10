import { cleanup, render, screen } from "@testing-library/react";
import { afterEach, expect, it } from "vitest";
import Brand from "./Brand";

afterEach(cleanup);
it("shows the decorative mark and the product name", () => {
  const { container } = render(<Brand />);
  const home = screen.getByRole("link", { name: "PocketContext Drop home" });
  expect(home).toHaveAttribute("href", "#/");
  expect(home).toContainElement(screen.getByText("Beta"));
  expect(screen.getByText("PocketContext")).toBeInTheDocument();
  expect(screen.getByText("Drop")).toBeInTheDocument();
  const mark = container.querySelector("svg")!;
  expect(mark).toHaveAttribute("aria-hidden", "true");
  expect(mark).toHaveAttribute("viewBox", "0 0 32 32");
});
