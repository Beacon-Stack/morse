import { useQuery } from "@tanstack/react-query";
import { apiFetch } from "./client";

export interface MediaRoot {
  path: string;
  exists: boolean;
  writable: boolean;
}

export type PulseState = "disabled" | "connecting" | "connected" | "failed";

export interface PulseStatus {
  state: PulseState;
  url: string;
  service_id?: string;
  advertise_url?: string;
  error?: string;
}

/** GET /api/v1/system/status. Mirrors systemStatusBody in internal/api/v1/system.go. */
export interface SystemStatus {
  app_name: string;
  version: string;
  build_time: string;
  go_version: string;
  start_time: string;
  uptime_seconds: number;
  db_path: string;
  config_file: string;
  media_roots: MediaRoot[];
  ffprobe: { available: boolean; path: string };
  pulse: PulseStatus;
}

export function useSystemStatus() {
  return useQuery({
    queryKey: ["system", "status"],
    queryFn: () => apiFetch<SystemStatus>("/system/status"),
    refetchInterval: 15_000,
  });
}

export function useApiKey(enabled: boolean) {
  return useQuery({
    queryKey: ["system", "apikey"],
    queryFn: () => apiFetch<{ api_key: string }>("/system/apikey"),
    enabled,
    staleTime: Infinity,
  });
}
