import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "./App";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("App", () => {
  it("renders runs list brand", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const path=String(input);
        const data=path==="/v1/repos"?{repos:[]}:path==="/v1/attention"?{items:[]}:path==="/v1/queue"?{paused:false,entries:[]}:[];
        return new Response(JSON.stringify(data),{status:200,headers:{"Content-Type":"application/json"}});
      }),
    );

    render(
      <MemoryRouter initialEntries={["/"]}>
        <App />
      </MemoryRouter>,
    );

    expect(
      await screen.findByRole("heading", { name: "Shuttle" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "New run" })).toHaveAttribute(
      "href",
      "/runs/new",
    );
  });
});
