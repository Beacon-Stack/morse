import { useState } from "react";
import { toast } from "sonner";
import PageHeader from "@beacon-shared/PageHeader";
import { card, sectionHeader } from "@/lib/styles";
import { useApiKey } from "@/api/system";
import SecuritySection from "@/pages/settings/app/SecuritySection";

const button = {
  padding: "6px 12px",
  fontSize: 13,
  fontWeight: 500,
  borderRadius: 6,
  border: "1px solid var(--color-border-default)",
  background: "var(--color-bg-elevated)",
  color: "var(--color-text-primary)",
  cursor: "pointer",
} as const;

/** The key other apps and scripts use. Hidden until asked for. */
function ApiKeyCard() {
  const [shown, setShown] = useState(false);
  const { data, error, isFetching } = useApiKey(shown);

  async function copy() {
    if (!data) return;
    try {
      await navigator.clipboard.writeText(data.api_key);
      toast.success("API key copied");
    } catch {
      toast.error("Could not copy. Select the key and copy it by hand.");
    }
  }

  return (
    <section style={card} aria-labelledby="sec-apikey">
      <p id="sec-apikey" style={sectionHeader}>
        API key
      </p>
      <p style={{ margin: "0 0 12px", fontSize: 13, lineHeight: 1.5, color: "var(--color-text-secondary)" }}>
        Scripts and other apps send this as the <code>X-Api-Key</code> header. Pilot and Prism get it from
        Pulse automatically, so you only need it for your own tools.
      </p>
      {!shown && (
        <button type="button" style={button} onClick={() => setShown(true)}>
          Show API key
        </button>
      )}
      {shown && isFetching && <p style={{ margin: 0, fontSize: 13, color: "var(--color-text-secondary)" }}>Loading…</p>}
      {shown && error && (
        <p role="alert" style={{ margin: 0, fontSize: 13, color: "var(--color-danger)" }}>
          Could not load the API key: {error.message}
        </p>
      )}
      {shown && data && (
        <div style={{ display: "flex", flexWrap: "wrap", gap: 8, alignItems: "center" }}>
          <code
            style={{
              flex: "1 1 280px",
              minWidth: 0,
              padding: "6px 10px",
              borderRadius: 6,
              fontSize: 12,
              overflowWrap: "anywhere",
              background: "var(--color-bg-subtle)",
              color: "var(--color-text-primary)",
            }}
          >
            {data.api_key}
          </code>
          <button type="button" style={button} onClick={() => void copy()}>
            Copy
          </button>
          <button type="button" style={button} onClick={() => setShown(false)}>
            Hide
          </button>
        </div>
      )}
    </section>
  );
}

export default function SecurityPage() {
  return (
    <div style={{ padding: 24, maxWidth: 900 }}>
      <PageHeader title="Security" description="Who can open Morse, and the key other apps use to reach it." />
      <div style={{ display: "flex", flexDirection: "column", gap: 16 }}>
        <SecuritySection />
        <ApiKeyCard />
      </div>
    </div>
  );
}
