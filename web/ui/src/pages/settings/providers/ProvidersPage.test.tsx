import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import ProvidersPage, { carries, waitingUntil } from "./ProvidersPage";
import type { Provider } from "@/api/subtitles";

const gestdown: Provider = { name: "gestdown", label: "Gestdown (Addic7ed)", media_types: ["episode"], requires_key: false };
const podnapisi: Provider = { name: "podnapisi", label: "Podnapisi.NET", media_types: ["episode", "movie"], requires_key: false };

function renderWith(body: unknown, status = 200) {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body), { status })));
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <ProvidersPage />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe("carries", () => {
  it("describes what a provider covers", () => {
    expect(carries(gestdown)).toBe("TV episodes");
    expect(carries(podnapisi)).toBe("TV episodes and movies");
    expect(carries({ ...gestdown, media_types: [] })).toBe("Nothing");
  });
});

describe("waitingUntil", () => {
  const now = new Date("2026-01-01T12:00:00Z");
  it("is null unless the back-off is still in the future", () => {
    expect(waitingUntil(gestdown, now)).toBeNull();
    expect(waitingUntil({ ...gestdown, throttled_until: "2026-01-01T11:00:00Z" }, now)).toBeNull();
    expect(waitingUntil({ ...gestdown, throttled_until: "not a date" }, now)).toBeNull();
    expect(waitingUntil({ ...gestdown, throttled_until: "2026-01-01T12:30:00Z" }, now)?.toISOString()).toBe(
      "2026-01-01T12:30:00.000Z",
    );
  });
});

describe("ProvidersPage", () => {
  it("lists providers with what they cover and their state", async () => {
    const soon = new Date(Date.now() + 30 * 60_000).toISOString();
    renderWith([gestdown, { ...podnapisi, throttled_until: soon }]);
    expect(await screen.findByText("Gestdown (Addic7ed)")).toBeInTheDocument();
    expect(screen.getByText("TV episodes · No account needed")).toBeInTheDocument();
    expect(screen.getByText("TV episodes and movies · No account needed")).toBeInTheDocument();
    expect(screen.getByText("Ready")).toBeInTheDocument();
    expect(screen.getByText(/^Paused until/)).toBeInTheDocument();
    expect(screen.getByText(/asked Morse to slow down/)).toBeInTheDocument();
  });

  it("shows an error when the list cannot be loaded", async () => {
    renderWith({ title: "boom" }, 500);
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load providers");
  });

  it("says so when there are none", async () => {
    renderWith([]);
    expect(await screen.findByText("No providers are set up.")).toBeInTheDocument();
  });
});
