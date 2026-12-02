import { useMutation, useQuery } from "@tanstack/react-query";
import { apiFetch } from "./client";

export type MediaType = "episode" | "movie";

/** GET /api/v1/providers. Mirrors providerBody in internal/api/v1/subtitles.go. */
export interface Provider {
  name: string;
  label: string;
  media_types: MediaType[];
  requires_key: boolean;
  throttled_until?: string;
}

/** POST /api/v1/search request body. */
export interface SearchRequest {
  media_type: MediaType;
  title: string;
  year?: number;
  season?: number;
  episode?: number;
  tvdb_id?: string;
  release_name?: string;
  file_path?: string;
  languages: string[];
  hearing_impaired?: boolean;
}

export interface Candidate {
  provider: string;
  id: string;
  language: string;
  hearing_impaired: boolean;
  forced: boolean;
  title: string;
  year?: number;
  season?: number;
  episode?: number;
  releases: string[];
  download_count: number;
  page_url?: string;
  score: number;
  score_percent: number;
  matches: string[];
}

export interface ProviderOutcome {
  name: string;
  label: string;
  status: "ok" | "skipped" | "throttled" | "error";
  found: number;
  detail?: string;
  throttled_until?: string;
}

export interface SearchResponse {
  results: Candidate[];
  providers: ProviderOutcome[];
}

/** POST /api/v1/download request body. */
export interface DownloadRequest {
  file_path: string;
  provider: string;
  subtitle_id: string;
  language: string;
  hearing_impaired?: boolean;
  forced?: boolean;
  overwrite?: boolean;
}

export interface DownloadResponse {
  path: string;
  language: string;
  bytes: number;
  encoding: string;
}

export function useProviders() {
  return useQuery({
    queryKey: ["providers"],
    queryFn: () => apiFetch<Provider[]>("/providers"),
    refetchInterval: 60_000,
  });
}

export function useSearchSubtitles() {
  return useMutation({
    mutationFn: (req: SearchRequest) =>
      apiFetch<SearchResponse>("/search", { method: "POST", body: JSON.stringify(req) }),
  });
}

export function useDownloadSubtitle() {
  return useMutation({
    mutationFn: (req: DownloadRequest) =>
      apiFetch<DownloadResponse>("/download", { method: "POST", body: JSON.stringify(req) }),
  });
}
