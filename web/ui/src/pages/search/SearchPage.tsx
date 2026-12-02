import { useState, type CSSProperties, type FormEvent } from "react";
import { toast } from "sonner";
import PageHeader from "@beacon-shared/PageHeader";
import { useConfirm } from "@beacon-shared/ConfirmDialog";
import { APIError } from "@/api/client";
import { card, sectionHeader } from "@/lib/styles";
import {
  useDownloadSubtitle,
  useSearchSubtitles,
  type Candidate,
  type MediaType,
  type ProviderOutcome,
  type SearchRequest,
} from "@/api/subtitles";

const label: CSSProperties = {
  display: "flex",
  flexDirection: "column",
  gap: 4,
  fontSize: 12,
  fontWeight: 500,
  color: "var(--color-text-secondary)",
};

const input: CSSProperties = {
  padding: "7px 10px",
  fontSize: 13,
  borderRadius: 6,
  border: "1px solid var(--color-border-default)",
  background: "var(--color-bg-elevated)",
  color: "var(--color-text-primary)",
  minWidth: 0,
};

const hint: CSSProperties = { fontSize: 12, fontWeight: 400, color: "var(--color-text-muted)" };

const primaryButton: CSSProperties = {
  padding: "8px 16px",
  fontSize: 13,
  fontWeight: 600,
  borderRadius: 6,
  border: "none",
  background: "var(--color-accent)",
  color: "var(--color-accent-fg)",
  cursor: "pointer",
};

const smallButton: CSSProperties = {
  padding: "5px 10px",
  fontSize: 12,
  fontWeight: 500,
  borderRadius: 6,
  border: "1px solid var(--color-border-default)",
  background: "var(--color-bg-elevated)",
  color: "var(--color-text-primary)",
  cursor: "pointer",
  whiteSpace: "nowrap",
};

const th: CSSProperties = {
  textAlign: "left",
  padding: "8px 10px",
  fontSize: 11,
  fontWeight: 600,
  letterSpacing: "0.06em",
  textTransform: "uppercase",
  color: "var(--color-text-muted)",
  borderBottom: "1px solid var(--color-border-subtle)",
  whiteSpace: "nowrap",
};

const td: CSSProperties = {
  padding: "10px",
  fontSize: 13,
  color: "var(--color-text-primary)",
  borderBottom: "1px solid var(--color-border-subtle)",
  verticalAlign: "top",
};

/** Splits "en, pt-BR  fr" into ["en", "pt-BR", "fr"]. */
export function parseLanguages(raw: string): string[] {
  return raw
    .split(/[\s,;]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export interface FormState {
  mediaType: MediaType;
  title: string;
  year: string;
  season: string;
  episode: string;
  tvdbId: string;
  filePath: string;
  languages: string;
  hearingImpaired: boolean;
}

/** Turns the form into a request, or says what is missing. */
export function buildRequest(f: FormState): { request?: SearchRequest; error?: string } {
  const title = f.title.trim();
  if (!title) return { error: "Enter a title." };
  const languages = parseLanguages(f.languages);
  if (languages.length === 0) return { error: "Enter at least one language, for example en." };

  const req: SearchRequest = { media_type: f.mediaType, title, languages };
  const year = Number.parseInt(f.year, 10);
  if (f.year.trim() && (!Number.isInteger(year) || year < 1880 || year > 2200)) {
    return { error: "Year must be a four-digit year." };
  }
  if (f.year.trim()) req.year = year;

  if (f.mediaType === "episode") {
    const season = Number.parseInt(f.season, 10);
    const episode = Number.parseInt(f.episode, 10);
    if (!Number.isInteger(season) || season < 0) return { error: "Enter the season number." };
    if (!Number.isInteger(episode) || episode < 1) return { error: "Enter the episode number." };
    req.season = season;
    req.episode = episode;
    if (f.tvdbId.trim()) req.tvdb_id = f.tvdbId.trim();
  }
  if (f.filePath.trim()) req.file_path = f.filePath.trim();
  if (f.hearingImpaired) req.hearing_impaired = true;
  return { request: req };
}

const matchLabels: Record<string, string> = {
  title: "Title",
  year: "Year",
  season: "Season",
  episode: "Episode",
  release_group: "Release group",
  source: "Source",
  audio_codec: "Audio",
  resolution: "Resolution",
  video_codec: "Video codec",
  hearing_impaired: "HI preference",
};

function scoreColor(percent: number): string {
  if (percent >= 90) return "var(--color-success)";
  if (percent >= 70) return "var(--color-warning)";
  return "var(--color-text-muted)";
}

function ProviderSummary({ providers }: { providers: ProviderOutcome[] }) {
  return (
    <ul style={{ listStyle: "none", margin: 0, padding: 0, display: "flex", flexDirection: "column", gap: 4 }}>
      {providers.map((p) => {
        const bad = p.status === "error" || p.status === "throttled";
        return (
          <li key={p.name} style={{ fontSize: 12, color: bad ? "var(--color-danger)" : "var(--color-text-secondary)" }}>
            <strong style={{ fontWeight: 600 }}>{p.label}</strong>
            {": "}
            {p.status === "ok" && `${p.found} found`}
            {p.status === "skipped" && `not searched (${p.detail})`}
            {p.status === "throttled" && `asked us to slow down (${p.detail}); try again later`}
            {p.status === "error" && `could not be searched (${p.detail})`}
          </li>
        );
      })}
    </ul>
  );
}

export default function SearchPage() {
  const [form, setForm] = useState<FormState>({
    mediaType: "episode",
    title: "",
    year: "",
    season: "",
    episode: "",
    tvdbId: "",
    filePath: "",
    languages: "en",
    hearingImpaired: false,
  });
  const [formError, setFormError] = useState<string | null>(null);
  // The file path the shown results were searched with: a download saves
  // beside that file even if the form is edited afterwards.
  const [searchedPath, setSearchedPath] = useState("");
  const [savedIds, setSavedIds] = useState<Record<string, string>>({});

  const search = useSearchSubtitles();
  const download = useDownloadSubtitle();
  const confirm = useConfirm();

  const set = <K extends keyof FormState>(key: K, value: FormState[K]) => setForm((f) => ({ ...f, [key]: value }));

  function onSubmit(e: FormEvent) {
    e.preventDefault();
    const { request, error } = buildRequest(form);
    if (!request) {
      setFormError(error ?? "Check the form.");
      return;
    }
    setFormError(null);
    setSavedIds({});
    setSearchedPath(request.file_path ?? "");
    search.mutate(request);
  }

  async function onDownload(c: Candidate, overwrite = false) {
    const key = `${c.provider}/${c.id}`;
    try {
      const res = await download.mutateAsync({
        file_path: searchedPath,
        provider: c.provider,
        subtitle_id: c.id,
        language: c.language,
        hearing_impaired: c.hearing_impaired,
        forced: c.forced,
        overwrite,
      });
      setSavedIds((s) => ({ ...s, [key]: res.path }));
      toast.success(`Saved ${res.path.split("/").pop()}`);
    } catch (err) {
      if (err instanceof APIError && err.status === 409 && !overwrite) {
        const ok = await confirm({
          title: "Replace the existing subtitle?",
          message: "This video already has a subtitle file in that language. Replacing it cannot be undone.",
          confirmLabel: "Replace",
          danger: true,
        });
        if (ok) await onDownload(c, true);
        return;
      }
      toast.error(err instanceof Error ? err.message : "Download failed.");
    }
  }

  const isEpisode = form.mediaType === "episode";
  const data = search.data;

  return (
    <div style={{ padding: 24, maxWidth: 1100 }}>
      <PageHeader
        title="Search"
        description="Look up subtitles for one video and save the one you want next to it."
      />

      <form onSubmit={onSubmit} style={{ ...card, marginBottom: 16 }} noValidate>
        <p style={sectionHeader}>Video</p>
        <div style={{ display: "grid", gridTemplateColumns: "repeat(auto-fit, minmax(150px, 1fr))", gap: 12 }}>
          <label style={label}>
            Type
            <select
              style={input}
              value={form.mediaType}
              onChange={(e) => set("mediaType", e.target.value as MediaType)}
            >
              <option value="episode">TV episode</option>
              <option value="movie">Movie</option>
            </select>
          </label>
          <label style={{ ...label, gridColumn: "span 2" }}>
            {isEpisode ? "Series title" : "Movie title"}
            <input style={input} value={form.title} onChange={(e) => set("title", e.target.value)} autoComplete="off" />
          </label>
          <label style={label}>
            Year
            <input style={input} inputMode="numeric" value={form.year} onChange={(e) => set("year", e.target.value)} />
          </label>
          {isEpisode && (
            <>
              <label style={label}>
                Season
                <input
                  style={input}
                  inputMode="numeric"
                  value={form.season}
                  onChange={(e) => set("season", e.target.value)}
                />
              </label>
              <label style={label}>
                Episode
                <input
                  style={input}
                  inputMode="numeric"
                  value={form.episode}
                  onChange={(e) => set("episode", e.target.value)}
                />
              </label>
              <label style={label}>
                TVDB ID <span style={hint}>optional</span>
                <input
                  style={input}
                  inputMode="numeric"
                  value={form.tvdbId}
                  onChange={(e) => set("tvdbId", e.target.value)}
                />
              </label>
            </>
          )}
          <label style={label}>
            Languages
            <input
              style={input}
              value={form.languages}
              onChange={(e) => set("languages", e.target.value)}
              placeholder="en, pt-BR"
              autoComplete="off"
            />
          </label>
        </div>

        <label style={{ ...label, marginTop: 12 }}>
          Video file path <span style={hint}>needed to save a subtitle; also improves matching</span>
          <input
            style={{ ...input, fontFamily: "var(--font-mono, monospace)" }}
            value={form.filePath}
            onChange={(e) => set("filePath", e.target.value)}
            placeholder="/data/tv/Show/Season 01/Show.S01E01.1080p.WEB.h264-GROUP.mkv"
            autoComplete="off"
            spellCheck={false}
          />
        </label>

        <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 16, marginTop: 14 }}>
          <button type="submit" style={{ ...primaryButton, opacity: search.isPending ? 0.6 : 1 }} disabled={search.isPending}>
            {search.isPending ? "Searching…" : "Search"}
          </button>
          <label style={{ display: "flex", alignItems: "center", gap: 6, fontSize: 13, color: "var(--color-text-secondary)" }}>
            <input
              type="checkbox"
              checked={form.hearingImpaired}
              onChange={(e) => set("hearingImpaired", e.target.checked)}
            />
            Prefer hearing-impaired subtitles
          </label>
          {formError && (
            <span role="alert" style={{ fontSize: 13, color: "var(--color-danger)" }}>
              {formError}
            </span>
          )}
        </div>
      </form>

      {search.isError && (
        <div role="alert" style={{ ...card, fontSize: 13, color: "var(--color-danger)" }}>
          Search failed: {search.error.message}
        </div>
      )}

      {data && !search.isPending && (
        <section style={card} aria-label="Results">
          <div style={{ display: "flex", flexWrap: "wrap", justifyContent: "space-between", gap: 12, marginBottom: 12 }}>
            <p style={{ ...sectionHeader, margin: 0 }}>
              {data.results.length} {data.results.length === 1 ? "result" : "results"}
            </p>
            <ProviderSummary providers={data.providers} />
          </div>

          {data.results.length === 0 ? (
            <p style={{ margin: 0, fontSize: 13, color: "var(--color-text-secondary)" }}>
              No subtitles found. Check the title and numbers, or try another language.
            </p>
          ) : (
            <>
              {!searchedPath && (
                <p style={{ margin: "0 0 10px", fontSize: 12, color: "var(--color-text-muted)" }}>
                  Enter the video file path and search again to save one of these.
                </p>
              )}
              <div style={{ overflowX: "auto" }}>
                <table style={{ width: "100%", borderCollapse: "collapse" }}>
                  <thead>
                    <tr>
                      <th style={th}>Match</th>
                      <th style={th}>Language</th>
                      <th style={th}>Made for</th>
                      <th style={th}>Source</th>
                      <th style={{ ...th, textAlign: "right" }}>Downloads</th>
                      <th style={th} />
                    </tr>
                  </thead>
                  <tbody>
                    {data.results.map((c) => {
                      const key = `${c.provider}/${c.id}`;
                      const provider = data.providers.find((p) => p.name === c.provider);
                      const details = c.matches.filter((m) => !["title", "year", "season", "episode"].includes(m));
                      return (
                        <tr key={key}>
                          <td style={{ ...td, whiteSpace: "nowrap" }}>
                            <span style={{ fontWeight: 600, color: scoreColor(c.score_percent) }}>{c.score_percent}%</span>
                          </td>
                          <td style={{ ...td, whiteSpace: "nowrap" }}>
                            {c.language}
                            {c.hearing_impaired && <span style={hint}> · HI</span>}
                            {c.forced && <span style={hint}> · forced</span>}
                          </td>
                          <td style={{ ...td, overflowWrap: "anywhere" }}>
                            {c.releases.length > 0 ? c.releases[0] : <span style={hint}>Not stated</span>}
                            {details.length > 0 && (
                              <div style={{ ...hint, marginTop: 2 }}>
                                Matches your file: {details.map((m) => matchLabels[m] ?? m).join(", ")}
                              </div>
                            )}
                          </td>
                          <td style={{ ...td, whiteSpace: "nowrap" }}>{provider?.label ?? c.provider}</td>
                          <td style={{ ...td, textAlign: "right" }}>{c.download_count.toLocaleString()}</td>
                          <td style={{ ...td, textAlign: "right" }}>
                            {savedIds[key] ? (
                              <span style={{ fontSize: 12, color: "var(--color-success)" }}>Saved</span>
                            ) : (
                              <button
                                type="button"
                                style={{ ...smallButton, opacity: !searchedPath || download.isPending ? 0.5 : 1 }}
                                disabled={!searchedPath || download.isPending}
                                title={searchedPath ? undefined : "Enter the video file path and search again"}
                                onClick={() => void onDownload(c)}
                              >
                                Save
                              </button>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </>
          )}
        </section>
      )}
    </div>
  );
}
