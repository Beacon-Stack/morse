import { BrowserRouter, Routes, Route } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { Toaster } from "sonner";
import "./index.css";

import { ConfirmProvider } from "@beacon-shared/ConfirmDialog";
import { ErrorBoundary } from "@/components/ErrorBoundary";
import Shell from "@/layouts/Shell";
import ComingSoonPage from "@/pages/ComingSoonPage";
import LoginPage from "@/pages/login/LoginPage";
import SecurityPage from "@/pages/settings/security/SecurityPage";
import SystemPage from "@/pages/settings/system/SystemPage";
import LogsPage from "@/pages/settings/system/Logs";

const queryClient = new QueryClient({
  defaultOptions: { queries: { retry: 1, refetchOnWindowFocus: false } },
});

export default function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <ConfirmProvider>
        <BrowserRouter>
          <ErrorBoundary>
            <Routes>
              <Route path="login" element={<LoginPage />} />
              <Route element={<Shell />}>
                <Route
                  index
                  element={
                    <ComingSoonPage
                      title="Wanted"
                      description="Videos that are still missing a subtitle."
                      detail="This page will list every video Morse is still looking for subtitles for, with when it will search next and a button to search now."
                    />
                  }
                />
                <Route
                  path="history"
                  element={
                    <ComingSoonPage
                      title="History"
                      description="Subtitles Morse has downloaded."
                      detail="This page will show each subtitle Morse downloaded or replaced, which source it came from and how well it matched."
                    />
                  }
                />
                <Route
                  path="blocklist"
                  element={
                    <ComingSoonPage
                      title="Blocklist"
                      description="Subtitles Morse will not pick again."
                      detail="This page will list subtitles you rejected for a video, so Morse picks a different one next time."
                    />
                  }
                />
                <Route
                  path="settings/providers"
                  element={
                    <ComingSoonPage
                      title="Providers"
                      description="The sites Morse downloads subtitles from."
                      detail="This page will let you add OpenSubtitles, SubDL and Podnapisi, enter their keys and test the connection."
                    />
                  }
                />
                <Route
                  path="settings/languages"
                  element={
                    <ComingSoonPage
                      title="Language Profiles"
                      description="Which subtitle languages you want."
                      detail="This page will let you choose the languages to download, in order of preference, and how close a match has to be."
                    />
                  }
                />
                <Route path="settings/security" element={<SecurityPage />} />
                <Route path="settings/system" element={<SystemPage />} />
                <Route path="settings/system/logs" element={<LogsPage />} />
              </Route>
            </Routes>
          </ErrorBoundary>
        </BrowserRouter>
      </ConfirmProvider>
      <Toaster
        theme="dark"
        position="bottom-right"
        expand
        toastOptions={{
          style: {
            background: "var(--color-bg-elevated)",
            border: "1px solid var(--color-border-default)",
            color: "var(--color-text-primary)",
          },
        }}
      />
    </QueryClientProvider>
  );
}
