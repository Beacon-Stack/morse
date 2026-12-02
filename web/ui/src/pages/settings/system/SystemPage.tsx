import type { ReactNode } from "react";
import PageHeader from "@beacon-shared/PageHeader";
import { card, sectionHeader } from "@/lib/styles";
import { useSystemStatus, type MediaRoot, type PulseStatus } from "@/api/system";

type Tone = "ok" | "warn" | "bad" | "idle";

const toneColor: Record<Tone, string> = {
  ok: "var(--color-success)",
  warn: "var(--color-warning)",
  bad: "var(--color-danger)",
  idle: "var(--color-text-muted)",
};

function StatusPill({ tone, children }: { tone: Tone; children: ReactNode }) {
  const color = toneColor[tone];
  return (
    <span
      style={{
        display: "inline-flex",
        alignItems: "center",
        padding: "2px 8px",
        borderRadius: 4,
        fontSize: 12,
        fontWeight: 500,
        whiteSpace: "nowrap",
        color,
        background: tone === "idle" ? "var(--color-bg-subtle)" : `color-mix(in srgb, ${color} 12%, transparent)`,
      }}
    >
      {children}
    </span>
  );
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div
      style={{
        display: "flex",
        flexWrap: "wrap",
        alignItems: "baseline",
        gap: "4px 16px",
        padding: "10px 0",
        borderTop: "1px solid var(--color-border-subtle)",
        fontSize: 13,
      }}
    >
      <span style={{ flex: "0 0 150px", color: "var(--color-text-secondary)" }}>{label}</span>
      <span style={{ flex: "1 1 240px", minWidth: 0, color: "var(--color-text-primary)", overflowWrap: "anywhere" }}>
        {children}
      </span>
    </div>
  );
}

const mono = { fontFamily: "var(--font-mono, monospace)", fontSize: 12 } as const;
const hint = { margin: "6px 0 0", fontSize: 12, lineHeight: 1.5, color: "var(--color-text-muted)" } as const;

export function formatUptime(seconds: number): string {
  const s = Math.max(0, Math.floor(seconds));
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d > 0) return `${d}d ${h}h`;
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m`;
  return `${s}s`;
}

export function pulseSummary(p: PulseStatus): { tone: Tone; label: string; detail: string } {
  switch (p.state) {
    case "connected":
      return {
        tone: "ok",
        label: "Connected",
        detail: "Pilot and Prism can find Morse through Pulse.",
      };
    case "connecting":
      return {
        tone: "warn",
        label: "Connecting",
        detail: "Registering with Pulse. This retries for about two minutes if Pulse is not up yet.",
      };
    case "failed":
      return {
        tone: "bad",
        label: "Not connected",
        detail: "Pulse could not be reached, so other apps cannot find Morse. Check the Pulse address and API key, then restart Morse.",
      };
    default:
      return {
        tone: "idle",
        label: "Not set up",
        detail: p.url
          ? "A Pulse address is set but no API key. Set MORSE_PULSE_API_KEY and restart Morse."
          : "Set MORSE_PULSE_URL and MORSE_PULSE_API_KEY so Pilot and Prism can find Morse.",
      };
  }
}

export function mediaRootSummary(r: MediaRoot): { tone: Tone; label: string } {
  if (!r.exists) return { tone: "bad", label: "Not found" };
  if (!r.writable) return { tone: "bad", label: "Read-only" };
  return { tone: "ok", label: "Writable" };
}

export default function SystemPage() {
  const { data, error, isLoading } = useSystemStatus();

  return (
    <div style={{ padding: 24, maxWidth: 900 }}>
      <PageHeader title="System" description="What Morse is running and what it is connected to." />

      {isLoading && <p style={{ fontSize: 13, color: "var(--color-text-secondary)" }}>Loading…</p>}
      {error && (
        <div role="alert" style={{ ...card, color: "var(--color-danger)", fontSize: 13 }}>
          Could not load system status: {error.message}
        </div>
      )}

      {data && (
        <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
          <section style={card} aria-labelledby="sys-pulse">
            <p id="sys-pulse" style={sectionHeader}>
              Pulse
            </p>
            {(() => {
              const s = pulseSummary(data.pulse);
              return (
                <>
                  <div style={{ display: "flex", flexWrap: "wrap", alignItems: "center", gap: 10 }}>
                    <StatusPill tone={s.tone}>{s.label}</StatusPill>
                    <span style={{ fontSize: 13, color: "var(--color-text-secondary)" }}>{s.detail}</span>
                  </div>
                  <div style={{ marginTop: 12 }}>
                    {data.pulse.url && (
                      <Row label="Pulse address">
                        <span style={mono}>{data.pulse.url}</span>
                      </Row>
                    )}
                    {data.pulse.advertise_url && (
                      <Row label="Morse is reachable at">
                        <span style={mono}>{data.pulse.advertise_url}</span>
                        <p style={hint}>
                          Other apps call Morse at this address. If it is wrong, set ADVERTISE_HOST to this
                          machine's IP or DNS name.
                        </p>
                      </Row>
                    )}
                    {data.pulse.error && (
                      <Row label="Error">
                        <span style={{ ...mono, color: "var(--color-danger)" }}>{data.pulse.error}</span>
                      </Row>
                    )}
                  </div>
                </>
              );
            })()}
          </section>

          <section style={card} aria-labelledby="sys-media">
            <p id="sys-media" style={sectionHeader}>
              Media folders
            </p>
            <p style={{ ...hint, margin: "0 0 4px" }}>
              Morse only writes subtitles inside these folders. They must be the same paths Pilot and Prism use
              for your library. Change them with MORSE_MEDIA_ROOTS.
            </p>
            {data.media_roots.length === 0 && (
              <Row label="None">
                <StatusPill tone="bad">No folders set</StatusPill>
                <p style={hint}>Morse cannot save subtitles until a media folder is set.</p>
              </Row>
            )}
            {data.media_roots.map((r) => {
              const s = mediaRootSummary(r);
              return (
                <Row key={r.path} label="Folder">
                  <span style={{ display: "inline-flex", flexWrap: "wrap", alignItems: "center", gap: 8 }}>
                    <StatusPill tone={s.tone}>{s.label}</StatusPill>
                    <span style={mono}>{r.path}</span>
                  </span>
                </Row>
              );
            })}
            <Row label="Embedded tracks">
              <span style={{ display: "inline-flex", flexWrap: "wrap", alignItems: "center", gap: 8 }}>
                <StatusPill tone={data.ffprobe.available ? "ok" : "warn"}>
                  {data.ffprobe.available ? "ffprobe found" : "ffprobe missing"}
                </StatusPill>
                {data.ffprobe.available && <span style={mono}>{data.ffprobe.path}</span>}
              </span>
              {!data.ffprobe.available && (
                <p style={hint}>
                  Without ffprobe, Morse cannot see subtitles already inside a video file and may download a
                  language you already have. Install ffmpeg or set MORSE_MEDIA_FFPROBE_PATH.
                </p>
              )}
            </Row>
          </section>

          <section style={card} aria-labelledby="sys-about">
            <p id="sys-about" style={sectionHeader}>
              About
            </p>
            <Row label="Version">
              {data.version} <span style={{ color: "var(--color-text-muted)" }}>(built {data.build_time})</span>
            </Row>
            <Row label="Uptime">{formatUptime(data.uptime_seconds)}</Row>
            <Row label="Go">{data.go_version}</Row>
            <Row label="Database">
              <span style={mono}>{data.db_path}</span>
            </Row>
            <Row label="Config file">
              {data.config_file ? (
                <span style={mono}>{data.config_file}</span>
              ) : (
                <span style={{ color: "var(--color-text-muted)" }}>None (defaults and environment variables)</span>
              )}
            </Row>
          </section>
        </div>
      )}
    </div>
  );
}
