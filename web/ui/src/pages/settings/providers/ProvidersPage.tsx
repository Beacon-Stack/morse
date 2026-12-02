import PageHeader from "@beacon-shared/PageHeader";
import { card } from "@/lib/styles";
import { useProviders, type Provider } from "@/api/subtitles";

const typeLabels: Record<string, string> = { episode: "TV episodes", movie: "Movies" };

/** "TV episodes and movies", "TV episodes", or "Nothing". */
export function carries(p: Provider): string {
  const names = p.media_types.map((m) => typeLabels[m] ?? m);
  if (names.length === 0) return "Nothing";
  if (names.length === 1) return names[0];
  return `${names[0]} and ${names[1].toLowerCase()}`;
}

/** Whether the provider is still asking Morse to wait. */
export function waitingUntil(p: Provider, now: Date = new Date()): Date | null {
  if (!p.throttled_until) return null;
  const until = new Date(p.throttled_until);
  return Number.isNaN(until.getTime()) || until <= now ? null : until;
}

function Status({ provider }: { provider: Provider }) {
  const until = waitingUntil(provider);
  const color = until ? "var(--color-warning)" : "var(--color-success)";
  return (
    <span
      style={{
        display: "inline-flex",
        padding: "2px 8px",
        borderRadius: 4,
        fontSize: 12,
        fontWeight: 500,
        whiteSpace: "nowrap",
        color,
        background: `color-mix(in srgb, ${color} 12%, transparent)`,
      }}
    >
      {until ? `Paused until ${until.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}` : "Ready"}
    </span>
  );
}

export default function ProvidersPage() {
  const { data, error, isLoading } = useProviders();

  return (
    <div style={{ padding: 24, maxWidth: 900 }}>
      <PageHeader title="Providers" description="The sites Morse downloads subtitles from." />

      {isLoading && <p style={{ fontSize: 13, color: "var(--color-text-secondary)" }}>Loading…</p>}
      {error && (
        <div role="alert" style={{ ...card, fontSize: 13, color: "var(--color-danger)" }}>
          Could not load providers: {error.message}
        </div>
      )}

      {data && (
        <>
          <div style={{ display: "flex", flexDirection: "column", gap: 12 }}>
            {data.map((p) => (
              <section
                key={p.name}
                style={{ ...card, display: "flex", flexWrap: "wrap", alignItems: "center", gap: "8px 16px" }}
              >
                <div style={{ flex: "1 1 260px", minWidth: 0 }}>
                  <p style={{ margin: 0, fontSize: 14, fontWeight: 600, color: "var(--color-text-primary)" }}>{p.label}</p>
                  <p style={{ margin: "4px 0 0", fontSize: 13, color: "var(--color-text-secondary)" }}>
                    {carries(p)} · {p.requires_key ? "Needs an account" : "No account needed"}
                  </p>
                  {waitingUntil(p) && (
                    <p style={{ margin: "6px 0 0", fontSize: 12, color: "var(--color-text-muted)" }}>
                      This site asked Morse to slow down. Searches skip it until then.
                    </p>
                  )}
                </div>
                <Status provider={p} />
              </section>
            ))}
            {data.length === 0 && (
              <div style={{ ...card, fontSize: 13, color: "var(--color-text-secondary)" }}>No providers are set up.</div>
            )}
          </div>
          <p style={{ margin: "16px 0 0", fontSize: 12, lineHeight: 1.5, color: "var(--color-text-muted)" }}>
            These providers are built in and always on. Providers that need an account, such as OpenSubtitles,
            are not available yet.
          </p>
        </>
      )}
    </div>
  );
}
