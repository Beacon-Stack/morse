import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import SystemPage, { formatUptime, mediaRootSummary, pulseSummary } from "./SystemPage";
import type { SystemStatus } from "@/api/system";

const base: SystemStatus = {
  app_name: "Morse",
  version: "1.2.3",
  build_time: "2026-01-01T00:00:00Z",
  go_version: "go1.25",
  start_time: "2026-01-01T00:00:00Z",
  uptime_seconds: 3725,
  db_path: "/config/morse.db",
  config_file: "",
  media_roots: [{ path: "/data", exists: true, writable: true }],
  ffprobe: { available: true, path: "/usr/bin/ffprobe" },
  pulse: { state: "connected", url: "http://pulse:9696", service_id: "abc", advertise_url: "http://morse:8585" },
};

function renderWith(status: SystemStatus | { status: number }) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      "status" in status
        ? new Response(JSON.stringify({ title: "Server exploded" }), { status: status.status })
        : new Response(JSON.stringify(status), { status: 200 }),
    ),
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <SystemPage />
    </QueryClientProvider>,
  );
}

afterEach(() => vi.unstubAllGlobals());

describe("formatUptime", () => {
  it("picks the two largest units", () => {
    expect(formatUptime(5)).toBe("5s");
    expect(formatUptime(125)).toBe("2m");
    expect(formatUptime(3725)).toBe("1h 2m");
    expect(formatUptime(90000)).toBe("1d 1h");
    expect(formatUptime(-4)).toBe("0s");
  });
});

describe("pulseSummary", () => {
  it("tells the person what to do in each state", () => {
    expect(pulseSummary({ state: "connected", url: "http://p" }).tone).toBe("ok");
    expect(pulseSummary({ state: "connecting", url: "http://p" }).tone).toBe("warn");
    expect(pulseSummary({ state: "failed", url: "http://p", error: "x" }).tone).toBe("bad");
    expect(pulseSummary({ state: "disabled", url: "" }).detail).toContain("MORSE_PULSE_URL");
    // URL set but no key: the missing piece is the key, not the URL.
    const noKey = pulseSummary({ state: "disabled", url: "http://p" }).detail;
    expect(noKey).toContain("MORSE_PULSE_API_KEY");
    expect(noKey).not.toContain("MORSE_PULSE_URL");
  });
});

describe("mediaRootSummary", () => {
  it("flags folders Morse cannot write to", () => {
    expect(mediaRootSummary({ path: "/a", exists: true, writable: true })).toEqual({ tone: "ok", label: "Writable" });
    expect(mediaRootSummary({ path: "/a", exists: true, writable: false }).label).toBe("Read-only");
    expect(mediaRootSummary({ path: "/a", exists: false, writable: false }).label).toBe("Not found");
  });
});

describe("SystemPage", () => {
  it("shows the connection, folders and version", async () => {
    renderWith(base);
    expect(await screen.findByText("Connected")).toBeInTheDocument();
    expect(screen.getByText("http://morse:8585")).toBeInTheDocument();
    expect(screen.getByText("/data")).toBeInTheDocument();
    expect(screen.getByText("ffprobe found")).toBeInTheDocument();
    expect(screen.getByText("1h 2m")).toBeInTheDocument();
    expect(screen.getByText(/None \(defaults and environment variables\)/)).toBeInTheDocument();
  });

  it("explains a failed Pulse connection and missing ffprobe", async () => {
    renderWith({
      ...base,
      ffprobe: { available: false, path: "" },
      media_roots: [],
      pulse: { state: "failed", url: "http://pulse:9696", error: "connection refused" },
    });
    expect(await screen.findByText("Not connected")).toBeInTheDocument();
    expect(screen.getByText("connection refused")).toBeInTheDocument();
    expect(screen.getByText("ffprobe missing")).toBeInTheDocument();
    expect(screen.getByText("No folders set")).toBeInTheDocument();
  });

  it("shows an error instead of an empty page when the request fails", async () => {
    renderWith({ status: 500 });
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load system status");
  });
});
