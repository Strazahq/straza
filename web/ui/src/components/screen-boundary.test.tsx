import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { UPGRADED } from "@/lib/upgraded";
import { ScreenBoundary } from "./screen-boundary";

let explode = true;
let error = new Error("config.oidc is undefined");

function Screen() {
  if (explode) throw error;
  return <p>The screen rendered.</p>;
}

describe("the screen boundary", () => {
  afterEach(() => {
    vi.restoreAllMocks();
    explode = true;
    error = new Error("config.oidc is undefined");
  });

  it("keeps the sidebar when a screen throws and offers try again", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    render(
      <div>
        <nav aria-label="Areas"><a href="/console/servers">MCP servers</a></nav>
        <main>
          <ScreenBoundary>
            <Screen />
          </ScreenBoundary>
        </main>
      </div>,
    );
    expect(screen.getByRole("navigation", { name: "Areas" })).toBeTruthy();
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain("This screen hit an error.");
    expect(alert.textContent).toContain("config.oidc is undefined");
    expect(alert.textContent).toContain("Switch screens, or try again.");
    explode = false;
    await userEvent.click(screen.getByRole("button", { name: "try again" }));
    expect(screen.getByText("The screen rendered.")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("offers a reload alone when the screen is of another version of Straza", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    error = new Error(UPGRADED);
    render(<ScreenBoundary><Screen /></ScreenBoundary>);
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toBe("Straza was upgraded while this page was open. Reload the page.Reload");
    expect(screen.getAllByRole("button").map((b) => b.textContent)).toEqual(["Reload"]);
  });
});
