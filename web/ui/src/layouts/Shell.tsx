import { useEffect, useState } from "react";
import {
  Ban,
  Bookmark,
  FileText,
  History,
  KeyRound,
  Languages,
  LogOut,
  Search,
  Server,
  ShieldCheck,
} from "lucide-react";
import Shell, { type NavItem } from "@beacon-shared/Shell";
import { applyTheme } from "@/theme";
import { getAuthStatus, logout } from "@/lib/auth";

const mainNav: NavItem[] = [
  { to: "/", icon: Bookmark, label: "Wanted" },
  { to: "/search", icon: Search, label: "Search" },
  { to: "/history", icon: History, label: "History" },
  { to: "/blocklist", icon: Ban, label: "Blocklist" },
];

const settingsNav: NavItem[] = [
  { to: "/settings/providers", icon: KeyRound, label: "Providers" },
  { to: "/settings/languages", icon: Languages, label: "Language Profiles" },
  { to: "/settings/security", icon: ShieldCheck, label: "Security" },
  { to: "/settings/system", icon: Server, label: "System" },
  { to: "/settings/system/logs", icon: FileText, label: "Logs" },
];

// Two dashes: the letter M in Morse code.
function AppIcon() {
  return (
    <div
      aria-hidden
      style={{
        width: 32,
        height: 32,
        borderRadius: 8,
        background: "var(--color-accent)",
        display: "flex",
        alignItems: "center",
        justifyContent: "center",
        gap: 3,
        flexShrink: 0,
      }}
    >
      <span style={dash} />
      <span style={dash} />
    </div>
  );
}

const dash = {
  width: 9,
  height: 4,
  borderRadius: 2,
  background: "var(--color-accent-fg)",
} as const;

// Only a login session can be logged out of. On the local network there
// is nothing to log out of, so the button stays hidden.
function LogoutButton() {
  const [hasSession, setHasSession] = useState(false);
  useEffect(() => {
    getAuthStatus()
      .then((s) => setHasSession(s.method === "session"))
      .catch(() => setHasSession(false));
  }, []);
  if (!hasSession) return null;
  return (
    <button
      type="button"
      onClick={() => void logout()}
      style={{
        display: "flex",
        alignItems: "center",
        gap: 8,
        padding: "0 12px",
        height: 36,
        width: "100%",
        color: "var(--color-text-muted)",
        fontSize: 12,
        background: "none",
        border: "none",
        borderRadius: 6,
        cursor: "pointer",
        textAlign: "left",
      }}
    >
      <LogOut size={16} strokeWidth={1.5} style={{ flexShrink: 0 }} />
      <span>Log out</span>
    </button>
  );
}

export default function MorseShell() {
  useEffect(() => {
    applyTheme();
  }, []);

  return (
    <Shell
      appName="Morse"
      appIcon={<AppIcon />}
      mainNav={mainNav}
      settingsNav={settingsNav}
      collapsedStorageKey="morse-sidebar-collapsed"
      sidebarFooterExtras={<LogoutButton />}
    />
  );
}
