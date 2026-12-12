export const API_URL = process.env.NEXT_PUBLIC_API_URL || "/api/v1";

export interface GitHubInstallation {
  id: string;
  installation_id: number;
  account_login: string;
  account_type: string;
  status: string;
  /** Over the plan's GitHub account allowance: backups and restores are paused. */
  plan_paused?: boolean;
}

export interface GitHubPlanUsage {
  tier: string;
  /** -1 means unlimited. */
  account_limit: number;
  organization_limit: number;
  personal_limit: number;
  repository_limit: number;
  repositories_used: number;
  repositories_paused: number;
  organizations_used: number;
  personal_used: number;
  paused: number;
}

export function isPersonalAccount(accountType: string): boolean {
  return accountType.toLowerCase() === "user";
}

export function formatPlanLimit(used: number, limit: number): string {
  return limit < 0 ? `${used} / unlimited` : `${used} / ${limit}`;
}

export const planNames: Record<string, string> = { free: "Free", basic: "Free", growth: "Growth", enterprise: "Unlimited" };

export const planPausedMessage = "This GitHub connection is unavailable.";

export interface GitHubRepository {
  backup_interval: string;
  id: string;
  github_repo_id: number;
  full_name: string;
  private: boolean;
  default_branch: string;
  size_kb: number;
  archived: boolean;
  backup_enabled: boolean;
  repository_plan_paused?: boolean;
  last_backup_at?: string | null;
  next_backup_at?: string | null;
}

export interface GitHubStorageDestination {
  /** Older API responses omit provider and are treated as S3 destinations. */
  provider?: "s3" | "azure";
  bucket: string;
  region: string;
  role_arn: string;
  prefix: string;
  /** Older API responses omit auth_type and use IAM role authentication. */
  auth_type?: "role" | "access_keys" | "client_secret";
  /** Indicates saved keys exist without returning the credentials themselves. */
  has_access_keys?: boolean;
  azure_account?: string;
  azure_container?: string;
  azure_tenant_id?: string;
  azure_client_id?: string;
  /** Indicates a saved secret exists without returning it. */
  has_azure_client_secret?: boolean;
  external_id: string;
  retention_days: number;
  configured: boolean;
  trusted_principal_arn?: string;
}

export type StorageProvider = "s3" | "azure";

export function storageProvider(destination?: { provider?: StorageProvider }): StorageProvider {
  return destination?.provider === "azure" ? "azure" : "s3";
}

export function storageLocation(destination: {
  provider?: StorageProvider;
  bucket?: string;
  region?: string;
  prefix?: string;
  azure_account?: string;
  azure_container?: string;
}): string {
  if (storageProvider(destination) === "azure") {
    const path = [destination.azure_account, destination.azure_container, destination.prefix].filter(Boolean).join("/");
    return `Azure Blob · ${path}`;
  }
  return `s3://${destination.bucket || ""}${destination.prefix ? `/${destination.prefix}` : ""}${destination.region ? ` (${destination.region})` : ""}`;
}

export interface GitHubBackupRun {
  id: string;
  repository_id: string;
  status: string;
  started_at?: string | null;
  completed_at?: string | null;
  size_bytes: number;
  error_message?: string;
  created_at: string;
}

export interface GitHubRestoreRun {
  id: string;
  backup_run_id: string;
  target_repository_id: string;
  target_full_name?: string;
  source_installation_id?: string;
  target_installation_id?: string;
  status: string;
  error_message?: string;
  created_at: string;
}

export type RepositoryHealth = "healthy" | "failing" | "stale" | "pending" | "no_storage" | "paused";

export interface GitHubOverview {
  generated_at: string;
  window_days: number;
  totals: {
    connected_accounts: number;
    active_accounts: number;
    accounts_with_storage: number;
    repositories_known: number;
    repositories_protected: number;
    private_protected: number;
    succeeded_24h: number;
    failed_24h: number;
    succeeded_7d: number;
    failed_7d: number;
    success_rate_7d: number;
    in_progress: number;
    snapshots_in_window: number;
    bytes_in_window: number;
    last_success_at?: string;
    next_scheduled_at?: string;
  };
  installations: {
    id: string;
    account_login: string;
    account_type: string;
    status: string;
    storage_configured: boolean;
    provider?: StorageProvider;
    bucket?: string;
    region?: string;
    prefix?: string;
    azure_account?: string;
    azure_container?: string;
    repositories_known: number;
    repositories_protected: number;
    last_success_at?: string;
    plan_paused: boolean;
  }[];
  repositories: {
    id: string;
    installation_id: string;
    account_login: string;
    full_name: string;
    private: boolean;
    health: RepositoryHealth;
    last_success_at?: string;
    last_size_bytes: number;
    last_run_status?: string;
    last_run_at?: string;
    last_error?: string;
    next_backup_at?: string;
    snapshots_in_window: number;
  }[];
  daily: { date: string; succeeded: number; failed: number; bytes: number }[];
  recent_runs: {
    id: string;
    repository_id: string;
    full_name: string;
    status: string;
    created_at: string;
    completed_at?: string;
    size_bytes: number;
    error_message?: string;
  }[];
  health: Record<RepositoryHealth, number>;
  restores: { completed: number; failed: number; in_progress: number };
  plan: GitHubPlanUsage;
}

/** Thrown for non-2xx responses; status 410 means the App was uninstalled on GitHub. */
export class APIError extends Error {
  constructor(message: string, readonly status: number) {
    super(message);
  }
}

export async function githubAPI<T>(token: string, path: string, init: RequestInit = {}, fallbackError = "Request failed"): Promise<T> {
  const headers: Record<string, string> = { Authorization: "Bearer " + token };
  if (init.body) headers["Content-Type"] = "application/json";
  const response = await fetch(`${API_URL}${path}`, { ...init, headers });
  const data = await response.json().catch(() => ({}));
  if (!response.ok) throw new APIError(data.error || fallbackError, response.status);
  return data as T;
}

export function errorMessage(error: unknown, fallback: string): string {
  return error instanceof Error ? error.message : fallback;
}

export function formatBytes(bytes: number): string {
  if (!bytes) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  const exponent = Math.min(units.length - 1, Math.floor(Math.log(bytes) / Math.log(1024)));
  return `${(bytes / 1024 ** exponent).toFixed(exponent === 0 ? 0 : 1)} ${units[exponent]}`;
}

export function relativeTime(iso?: string | null, now = Date.now()): string {
  if (!iso) return "never";
  const format = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  const steps: [number, Intl.RelativeTimeFormatUnit][] = [[60, "second"], [60, "minute"], [24, "hour"], [30, "day"], [12, "month"]];
  let value = Math.round((new Date(iso).getTime() - now) / 1000);
  for (const [size, unit] of steps) {
    if (Math.abs(value) < size) return format.format(value, unit);
    value = Math.round(value / size);
  }
  return format.format(value, "year");
}

export function runStatusClass(status: string): string {
  if (status === "completed") return "text-emerald-400";
  if (status === "failed") return "text-rose-400";
  return "text-amber-300";
}

export const buttonPrimary =
  "inline-flex cursor-pointer items-center gap-2 rounded-lg bg-indigo-600 px-3 py-2 text-xs font-semibold text-white shadow-sm transition hover:bg-indigo-500 active:scale-[0.98] disabled:cursor-not-allowed disabled:opacity-50";
export const buttonSecondary =
  "inline-flex cursor-pointer items-center gap-2 rounded-lg border border-slate-600 bg-slate-800 px-3 py-2 text-xs font-semibold text-slate-100 shadow-sm transition hover:border-indigo-400 hover:bg-slate-700 hover:text-white active:scale-[0.98] disabled:cursor-not-allowed disabled:opacity-50";
