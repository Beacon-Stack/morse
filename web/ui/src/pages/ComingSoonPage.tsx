import PageHeader from "@beacon-shared/PageHeader";
import { card } from "@/lib/styles";

interface ComingSoonPageProps {
  title: string;
  description: string;
  /** What this page will let you do, in one or two sentences. */
  detail: string;
}

/** Stands in for a page whose backend is not built yet. */
export default function ComingSoonPage({ title, description, detail }: ComingSoonPageProps) {
  return (
    <div style={{ padding: 24, maxWidth: 900 }}>
      <PageHeader title={title} description={description} />
      <div style={{ ...card, padding: 40, textAlign: "center" }}>
        <p style={{ margin: 0, fontSize: 14, fontWeight: 500, color: "var(--color-text-secondary)" }}>
          Not available yet
        </p>
        <p style={{ margin: "6px auto 0", maxWidth: 520, fontSize: 13, lineHeight: 1.5, color: "var(--color-text-muted)" }}>
          {detail}
        </p>
      </div>
    </div>
  );
}
