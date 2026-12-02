import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ConfirmProvider } from "@beacon-shared/ConfirmDialog";
import SearchPage, { buildRequest, parseLanguages, type FormState } from "./SearchPage";

const form: FormState = {
  mediaType: "episode",
  title: " Breaking Bad ",
  year: "2008",
  season: "1",
  episode: "1",
  tvdbId: "81189",
  filePath: " /data/tv/bb.mkv ",
  languages: "en, pt-BR",
  hearingImpaired: false,
};

describe("parseLanguages", () => {
  it("accepts commas, spaces and semicolons", () => {
    expect(parseLanguages("en, pt-BR  fr;de")).toEqual(["en", "pt-BR", "fr", "de"]);
    expect(parseLanguages("  ")).toEqual([]);
  });
});

describe("buildRequest", () => {
  it("builds an episode request", () => {
    expect(buildRequest(form).request).toEqual({
      media_type: "episode",
      title: "Breaking Bad",
      year: 2008,
      season: 1,
      episode: 1,
      tvdb_id: "81189",
      file_path: "/data/tv/bb.mkv",
      languages: ["en", "pt-BR"],
    });
  });

  it("leaves episode fields out of a movie request", () => {
    const { request } = buildRequest({ ...form, mediaType: "movie", year: "", filePath: "" });
    expect(request).toEqual({ media_type: "movie", title: "Breaking Bad", languages: ["en", "pt-BR"] });
  });

  it("says what is missing", () => {
    expect(buildRequest({ ...form, title: " " }).error).toMatch(/title/i);
    expect(buildRequest({ ...form, languages: "" }).error).toMatch(/language/i);
    expect(buildRequest({ ...form, season: "" }).error).toMatch(/season/i);
    expect(buildRequest({ ...form, episode: "0" }).error).toMatch(/episode/i);
    expect(buildRequest({ ...form, year: "08" }).error).toMatch(/year/i);
    // Season 0 is specials: allowed.
    expect(buildRequest({ ...form, season: "0" }).request?.season).toBe(0);
  });
});

const searchBody = {
  results: [
    {
      provider: "gestdown", id: "best", language: "en", hearing_impaired: false, forced: false, title: "Breaking Bad",
      releases: ["Bluray-CtrlHD"], download_count: 506, score: 354, score_percent: 98,
      matches: ["title", "year", "season", "episode", "release_group", "source"],
    },
    {
      provider: "gestdown", id: "other", language: "en", hearing_impaired: true, forced: false, title: "Breaking Bad",
      releases: [], download_count: 12, score: 330, score_percent: 91, matches: ["title", "year", "season", "episode"],
    },
  ],
  providers: [
    { name: "gestdown", label: "Gestdown (Addic7ed)", status: "ok", found: 2 },
    { name: "podnapisi", label: "Podnapisi.NET", status: "error", found: 0, detail: "connection refused" },
  ],
};

type Call = { url: string; body: Record<string, unknown> };

function setup(handlers: { download?: (call: Call) => Response; search?: unknown }) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const call = { url, body: init?.body ? JSON.parse(init.body as string) : {} };
      calls.push(call);
      if (url.endsWith("/search")) return new Response(JSON.stringify(handlers.search ?? searchBody), { status: 200 });
      if (url.endsWith("/download") && handlers.download) return handlers.download(call);
      return new Response("{}", { status: 404 });
    }),
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ConfirmProvider>
        <SearchPage />
      </ConfirmProvider>
    </QueryClientProvider>,
  );
  return calls;
}

async function fillAndSearch(user: ReturnType<typeof userEvent.setup>, withPath = true) {
  await user.type(screen.getByLabelText("Series title"), "Breaking Bad");
  await user.type(screen.getByLabelText("Season"), "1");
  await user.type(screen.getByLabelText("Episode"), "1");
  if (withPath) await user.type(screen.getByLabelText(/Video file path/), "/data/tv/bb.mkv");
  await user.click(screen.getByRole("button", { name: "Search" }));
}

afterEach(() => vi.unstubAllGlobals());

describe("SearchPage", () => {
  it("shows results best first with what matched and how each provider did", async () => {
    const user = userEvent.setup();
    setup({});
    await fillAndSearch(user);

    expect(await screen.findByText("98%")).toBeInTheDocument();
    expect(screen.getByText("2 results")).toBeInTheDocument();
    expect(screen.getByText("Matches your file: Release group, Source")).toBeInTheDocument();
    expect(screen.getByText("Not stated")).toBeInTheDocument();
    // A provider that failed is named, so "2 results" is not mistaken for the whole picture.
    expect(screen.getByText(/could not be searched \(connection refused\)/)).toBeInTheDocument();
  });

  it("validates before sending anything", async () => {
    const user = userEvent.setup();
    const calls = setup({});
    await user.click(screen.getByRole("button", { name: "Search" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Enter a title.");
    expect(calls).toHaveLength(0);
  });

  it("cannot save without a file path, and says how to fix it", async () => {
    const user = userEvent.setup();
    setup({});
    await fillAndSearch(user, false);
    await screen.findByText("98%");
    expect(screen.getByText(/Enter the video file path and search again/)).toBeInTheDocument();
    for (const b of screen.getAllByRole("button", { name: "Save" })) expect(b).toBeDisabled();
  });

  it("saves the chosen subtitle beside the searched file", async () => {
    const user = userEvent.setup();
    const calls = setup({
      download: () => new Response(JSON.stringify({ path: "/data/tv/bb.en.srt", language: "en", bytes: 10, encoding: "utf-8" })),
    });
    await fillAndSearch(user);
    const row = (await screen.findByText("98%")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Save" }));

    await waitFor(() => expect(within(row).getByText("Saved")).toBeInTheDocument());
    const dl = calls.find((c) => c.url.endsWith("/download"))!;
    expect(dl.body).toEqual({
      file_path: "/data/tv/bb.mkv", provider: "gestdown", subtitle_id: "best", language: "en",
      hearing_impaired: false, forced: false, overwrite: false,
    });
  });

  it("asks before replacing an existing subtitle, and only then overwrites", async () => {
    const user = userEvent.setup();
    const calls = setup({
      download: (call) =>
        call.body.overwrite
          ? new Response(JSON.stringify({ path: "/data/tv/bb.en.srt", language: "en", bytes: 10, encoding: "utf-8" }))
          : new Response(JSON.stringify({ title: "Conflict", detail: "exists" }), { status: 409 }),
    });
    await fillAndSearch(user);
    const row = (await screen.findByText("98%")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Save" }));

    expect(await screen.findByText("Replace the existing subtitle?")).toBeInTheDocument();
    expect(calls.filter((c) => c.url.endsWith("/download"))).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: "Replace" }));

    await waitFor(() => expect(within(row).getByText("Saved")).toBeInTheDocument());
    const downloads = calls.filter((c) => c.url.endsWith("/download"));
    expect(downloads).toHaveLength(2);
    expect(downloads[1].body.overwrite).toBe(true);
  });

  it("says so when nothing is found", async () => {
    const user = userEvent.setup();
    setup({ search: { results: [], providers: [{ name: "gestdown", label: "Gestdown", status: "ok", found: 0 }] } });
    await fillAndSearch(user);
    expect(await screen.findByText(/No subtitles found/)).toBeInTheDocument();
  });
});
