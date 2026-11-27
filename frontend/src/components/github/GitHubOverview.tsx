"use client";

import React, { useCallback, useEffect, useState } from "react";
import {
  AlertCircle,
  AlertTriangle,
  Building2,
  CalendarClock,
  CheckCircle2,
  Database,
  GitBranch,
  HardDrive,
  LoaderCircle,
  Lock,
  RefreshCw,
  RotateCcw,
  ShieldCheck,
  XCircle,
} from "lucide-react";
import {
  buttonPrimary,
  buttonSecondary,
  errorMessage,
  formatBytes,
  githubAPI,
  relativeTime,
  runStatusClass,
  storageLocation,
  type GitHubStorageDestination,
  type GitHubOverview as Overview,
  type RepositoryHealth,
} from "./api";

const healthStyle: Record<RepositoryHealth, { label: string; dot: string; text: string; bar: string }> = {
  healthy: { label: "Healthy", dot: "bg-emerald-400", text: "text-emerald-400", bar: "bg-emerald-500" },
  failing: { label: "Last run failed", dot: "bg-rose-400", text: "text-rose-400", bar: "bg-rose-500" },
  stale: { label: "Stale (>26h)", dot: "bg-amber-400", text: "text-amber-300", bar: "bg-amber-500" },
  pending: { label: "Awaiting first backup", dot: "bg-sky-400", text: "text-sky-300", bar: "bg-sky-500" },
  no_storage: { label: "No storage", dot: "bg-slate-400", text: "text-slate-300", bar: "bg-slate-500" },
  paused: { label: "Unavailable", dot: "bg-fuchsia-400", text: "text-fuchsia-300", bar: "bg-fuchsia-500" },
};

function StatCard({ icon: Icon, label, value, detail, tone = "text-indigo-400" }: {
  icon: React.ElementType;
  label: string;
  value: React.ReactNode;
  detail?: React.ReactNode;
  tone?: string;
}) {
  return (
    <div className="space-y-2 rounded-xl border border-slate-800 bg-slate-900/40 p-5">
      <div className="flex items-center justify-between text-xs text-slate-400">
        <span>{label}</span>
        <Icon className={`h-4 w-4 ${tone}`} />
      </div>
      <div className="text-2xl font-bold text-white">{value}</div>
      {detail && <div className="text-[11px] text-slate-500">{detail}</div>}
    </div>
  );
}

/** Org-wide health dashboard for GitHub repository backups. */
export default function GitHubOverview({
  token,
  onOpenRepositories,
  onOpenSettings,
}: {
  token: string;
  onOpenRepositories: () => void;
  onOpenSettings: () => void;
}) {
  const [overview, setOverview] = useState<Overview | null>(null);
  const [storageDestinations, setStorageDestinations] = useState<Record<string, GitHubStorageDestination>>({});
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const apply = useCallback((request: Promise<Overview>) => request
    .then((data) => {
      setOverview(data);
      setError("");
    })
    .catch((loadError: unknown) => setError(errorMessage(loadError, "Could not load the backup overview")))
    .finally(() => setLoading(false)), []);

  const load = useCallback(
    () => apply(githubAPI<Overview>(token, "/github/overview", {}, "Could not load the backup overview")),
    [token, apply],
  );

  useEffect(() => {
    if (token) void apply(githubAPI<Overview>(token, "/github/overview", {}, "Could not load the backup overview"));
  }, [token, apply]);

  const installationIDs = overview?.installations.map((installation) => installation.id).join(",") || "";
  useEffect(() => {
    if (!token || !installationIDs) return;
    let cancelled = false;
    void Promise.all(installationIDs.split(",").map(async (installationID) => {
      try {
        const destination = await githubAPI<GitHubStorageDestination>(
          token,
          `/github/installations/${installationID}/storage`,
          {},
          "Could not load storage destination",
        );
        return [installationID, destination] as const;
      } catch {
        return null;
      }
    })).then((entries) => {
      if (!cancelled) setStorageDestinations(Object.fromEntries(entries.filter((entry) => entry !== null)));
    });
    return () => {
      cancelled = true;
    };
  }, [installationIDs, token]);

  const refresh = () => {
    setLoading(true);
    void load();
  };

  // Keep in-flight runs fresh without the user reloading.
  useEffect(() => {
    if (!overview?.totals.in_progress) return;
    const timer = setInterval(() => void load(), 15000);
    return () => clearInterval(timer);
  }, [overview?.totals.in_progress, load]);

  if (loading && !overview) {
    return (
      <div className="flex items-center justify-center gap-2 rounded-xl border border-slate-800 bg-slate-900/40 p-16 text-sm text-slate-400">
        <LoaderCircle className="h-4 w-4 animate-spin" /> Loading backup overview...
      </div>
    );
  }
  if (!overview) {
    return (
      <div className="flex items-center justify-between gap-3 rounded-xl border border-rose-500/30 bg-rose-500/10 p-4 text-sm text-rose-300">
        <span className="flex items-center gap-2"><AlertCircle className="h-4 w-4" /> {error}</span>
        <button onClick={refresh} className={buttonSecondary}>Retry</button>
      </div>
    );
  }

  const { totals } = overview;

  if (totals.connected_accounts === 0) {
    return (
      <div className="rounded-2xl border border-slate-800 bg-gradient-to-br from-slate-900 to-indigo-950/40 p-10 text-center">
        <div className="mx-auto flex h-14 w-14 items-center justify-center rounded-2xl border border-indigo-500/30 bg-indigo-500/10">
          <GitBranch className="h-7 w-7 text-indigo-300" />
        </div>
        <h2 className="mt-5 text-2xl font-bold text-white">Back up your GitHub repositories</h2>
        <p className="mx-auto mt-2 max-w-xl text-sm leading-relaxed text-slate-400">
          Vault Backup snapshots your repositories every day, including full Git history, LFS objects and settings metadata,
          straight into an archive destination you own, and restores them in a couple of clicks.
        </p>
        <ol className="mx-auto mt-6 grid max-w-2xl gap-3 text-left text-xs text-slate-300 sm:grid-cols-3">
          {["Connect a GitHub organization or account", "Choose your own S3 bucket or Azure Blob container", "Pick repositories to protect"].map((step, index) => (
            <li key={step} className="rounded-lg border border-slate-800 bg-slate-900/60 p-3">
              <span className="mb-1 block text-[10px] font-bold uppercase text-indigo-300">Step {index + 1}</span>
              {step}
            </li>
          ))}
        </ol>
        <button onClick={onOpenSettings} className={`${buttonPrimary} mt-6`}>
          <Building2 className="h-3.5 w-3.5" /> Connect GitHub in Organization Settings
        </button>
      </div>
    );
  }

  const protectedCount = totals.repositories_protected;
  const atRisk = overview.health.failing + overview.health.stale + overview.health.no_storage + overview.health.paused;
  const successRate = totals.success_rate_7d < 0 ? "—" : `${Math.round(totals.success_rate_7d * 100)}%`;
  const maxDaily = Math.max(1, ...overview.daily.map((day) => day.succeeded + day.failed));
  const attention = overview.repositories.filter((repository) => repository.health !== "healthy");
  const accountsMissingStorage = overview.installations.filter((installation) => installation.status === "active" && !installation.storage_configured && !installation.plan_paused);

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold text-white">GitHub backup overview</h2>
          <p className="mt-0.5 text-xs text-slate-500">
            Last successful backup {relativeTime(totals.last_success_at)}
            {totals.next_scheduled_at ? ` · next scheduled ${relativeTime(totals.next_scheduled_at)}` : ""}
            {totals.in_progress ? ` · ${totals.in_progress} run(s) in progress` : ""}
          </p>
        </div>
        <button onClick={refresh} disabled={loading} className={buttonSecondary}>
          <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} /> Refresh
        </button>
      </div>

      {error && (
        <div className="flex items-center gap-2 rounded-lg border border-rose-500/30 bg-rose-500/10 p-3 text-xs text-rose-300">
          <AlertCircle className="h-3.5 w-3.5" /> {error}
        </div>
      )}

      {accountsMissingStorage.length > 0 && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-amber-500/30 bg-amber-500/5 p-4 text-xs text-amber-200">
          <span className="flex items-center gap-2">
            <AlertTriangle className="h-4 w-4 shrink-0" />
            {accountsMissingStorage.map((installation) => installation.account_login).join(", ")} {accountsMissingStorage.length === 1 ? "has" : "have"} no archive storage, so no backups will run.
          </span>
          <button onClick={onOpenSettings} className="cursor-pointer font-semibold underline underline-offset-2 hover:text-white">Configure storage</button>
        </div>
      )}

      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        <StatCard
          icon={ShieldCheck}
          label="Protected repositories"
          value={<>{protectedCount}<span className="text-sm font-medium text-slate-500"> / {totals.repositories_known}</span></>}
          detail={`${totals.private_protected} private · ${totals.repositories_known - protectedCount} not protected`}
          tone="text-emerald-400"
        />
        <StatCard
          icon={CheckCircle2}
          label="Success rate (7 days)"
          value={successRate}
          detail={`${totals.succeeded_7d} succeeded · ${totals.failed_7d} failed`}
          tone={totals.failed_7d > 0 ? "text-amber-400" : "text-emerald-400"}
        />
        <StatCard
          icon={atRisk > 0 ? AlertTriangle : CheckCircle2}
          label="Repositories at risk"
          value={<span className={atRisk > 0 ? "text-amber-300" : undefined}>{atRisk}</span>}
          detail={`${overview.health.failing} failing · ${overview.health.stale} stale · ${overview.health.no_storage} without storage${overview.health.paused ? ` · ${overview.health.paused} paused` : ""}`}
          tone={atRisk > 0 ? "text-amber-400" : "text-emerald-400"}
        />
        <StatCard
          icon={HardDrive}
          label={`Snapshots (${overview.window_days} days)`}
          value={totals.snapshots_in_window}
          detail={`${formatBytes(totals.bytes_in_window)} written to your archive storage`}
          tone="text-sky-400"
        />
      </div>

      <div className="grid gap-4 lg:grid-cols-3">
        <section className="rounded-xl border border-slate-800 bg-slate-900/40 p-5 lg:col-span-2">
          <div className="flex items-center justify-between">
            <h3 className="text-sm font-semibold text-white">Backup activity · last {overview.daily.length} days</h3>
            <div className="flex gap-3 text-[11px] text-slate-400">
              <span className="flex items-center gap-1"><span className="h-2 w-2 rounded-sm bg-emerald-500" /> Succeeded</span>
              <span className="flex items-center gap-1"><span className="h-2 w-2 rounded-sm bg-rose-500" /> Failed</span>
            </div>
          </div>
          <div className="mt-4 flex h-36 items-end gap-1.5">
            {overview.daily.map((day) => {
              const total = day.succeeded + day.failed;
              return (
                <div
                  key={day.date}
                  className="group relative flex h-full flex-1 flex-col justify-end"
                  title={`${day.date}: ${day.succeeded} succeeded, ${day.failed} failed, ${formatBytes(day.bytes)}`}
                >
                  <div className="flex w-full flex-col overflow-hidden rounded-t" style={{ height: `${(total / maxDaily) * 100}%` }}>
                    <div className="bg-rose-500" style={{ flexGrow: day.failed }} />
                    <div className="bg-emerald-500" style={{ flexGrow: day.succeeded }} />
                  </div>
                  {total === 0 && <div className="h-0.5 w-full rounded bg-slate-800" />}
                </div>
              );
            })}
          </div>
          <div className="mt-2 flex justify-between text-[10px] text-slate-500">
            <span>{overview.daily[0]?.date}</span>
            <span>Today: {totals.succeeded_24h} ok · {totals.failed_24h} failed (24h)</span>
            <span>{overview.daily[overview.daily.length - 1]?.date}</span>
          </div>
        </section>

        <section className="rounded-xl border border-slate-800 bg-slate-900/40 p-5">
          <h3 className="text-sm font-semibold text-white">Repository health</h3>
          {protectedCount > 0 ? (
            <>
              <div className="mt-4 flex h-2.5 overflow-hidden rounded-full bg-slate-800">
                {(Object.keys(healthStyle) as RepositoryHealth[]).map((health) => (
                  <div key={health} className={healthStyle[health].bar} style={{ width: `${(overview.health[health] / protectedCount) * 100}%` }} />
                ))}
              </div>
              <ul className="mt-4 space-y-2 text-xs">
                {(Object.keys(healthStyle) as RepositoryHealth[]).map((health) => (
                  <li key={health} className="flex items-center justify-between">
                    <span className="flex items-center gap-2 text-slate-300">
                      <span className={`h-2 w-2 rounded-full ${healthStyle[health].dot}`} /> {healthStyle[health].label}
                    </span>
                    <span className="font-semibold text-white">{overview.health[health]}</span>
                  </li>
                ))}
              </ul>
            </>
          ) : (
            <div className="mt-4 text-xs text-slate-400">
              No repositories are protected yet.
              <button onClick={onOpenRepositories} className="ml-1 cursor-pointer font-semibold text-indigo-300 hover:text-indigo-200">Choose repositories →</button>
            </div>
          )}
          <div className="mt-5 flex items-center justify-between border-t border-slate-800 pt-3 text-xs text-slate-400">
            <span className="flex items-center gap-1.5"><RotateCcw className="h-3.5 w-3.5" /> Restores</span>
            <span>
              <span className="text-emerald-400">{overview.restores.completed} done</span>
              {" · "}<span className="text-rose-400">{overview.restores.failed} failed</span>
              {overview.restores.in_progress ? <> · <span className="text-amber-300">{overview.restores.in_progress} running</span></> : null}
            </span>
          </div>
        </section>
      </div>

      <section className="rounded-xl border border-slate-800 bg-slate-900/40">
        <div className="flex items-center justify-between border-b border-slate-800 px-5 py-3">
          <h3 className="text-sm font-semibold text-white">Connected GitHub accounts</h3>
          <span className="text-xs text-slate-500">
            {totals.active_accounts} active · {totals.accounts_with_storage} with storage
          </span>
        </div>
        <div className="divide-y divide-slate-800/80">
          {overview.installations.map((installation) => (
            <div key={installation.id} className="grid items-center gap-2 px-5 py-3 text-xs sm:grid-cols-[1.4fr_1fr_1.6fr_1fr]">
              <div className="flex items-center gap-2">
                <Building2 className="h-4 w-4 text-slate-500" />
                <span className="font-medium text-slate-200">{installation.account_login}</span>
                <span className={`rounded-full px-1.5 py-0.5 text-[9px] font-semibold uppercase ${
                  installation.status === "active" ? "bg-emerald-500/10 text-emerald-400" : "bg-amber-500/10 text-amber-300"
                }`}>{installation.status}</span>
              </div>
              <span className="text-slate-400">{installation.repositories_protected} / {installation.repositories_known} protected</span>
              <span className="flex items-center gap-1.5 truncate text-slate-400">
                <Database className="h-3.5 w-3.5 shrink-0" />
                {installation.storage_configured
                  ? storageDestinations[installation.id]?.configured
                    ? storageLocation(storageDestinations[installation.id])
                    : installation.provider
                      ? storageLocation(installation)
                      : "Archive storage configured"
                  : <span className="text-amber-300">Storage not configured</span>}
              </span>
              <span className="text-slate-400 sm:text-right">Last success {relativeTime(installation.last_success_at)}</span>
            </div>
          ))}
        </div>
      </section>

      <div className="grid gap-4 lg:grid-cols-2">
        <section className="rounded-xl border border-slate-800 bg-slate-900/40">
          <div className="flex items-center justify-between border-b border-slate-800 px-5 py-3">
            <h3 className="text-sm font-semibold text-white">Needs attention</h3>
            <button onClick={onOpenRepositories} className="cursor-pointer text-xs font-medium text-indigo-300 hover:text-indigo-200">Manage repositories →</button>
          </div>
          <div className="max-h-80 divide-y divide-slate-800/80 overflow-y-auto">
            {attention.length === 0 ? (
              <p className="flex items-center gap-2 px-5 py-6 text-xs text-emerald-400">
                <CheckCircle2 className="h-4 w-4" />
                {protectedCount > 0 ? "Every protected repository has a recent successful backup." : "Nothing to report yet."}
              </p>
            ) : attention.map((repository) => (
              <div key={repository.id} className="px-5 py-3 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="flex min-w-0 items-center gap-1.5 truncate font-medium text-slate-200">
                    {repository.private && <Lock className="h-3 w-3 shrink-0 text-slate-500" />}
                    {repository.full_name}
                  </span>
                  <span className={`flex shrink-0 items-center gap-1.5 ${healthStyle[repository.health].text}`}>
                    <span className={`h-1.5 w-1.5 rounded-full ${healthStyle[repository.health].dot}`} />
                    {healthStyle[repository.health].label}
                  </span>
                </div>
                <p className="mt-1 text-slate-500">
                  Last success {relativeTime(repository.last_success_at)}
                  {repository.next_backup_at && repository.health !== "no_storage" ? ` · next ${relativeTime(repository.next_backup_at)}` : ""}
                </p>
                {repository.last_error && <p className="mt-1 break-words text-rose-300">{repository.last_error}</p>}
              </div>
            ))}
          </div>
        </section>

        <section className="rounded-xl border border-slate-800 bg-slate-900/40">
          <div className="flex items-center justify-between border-b border-slate-800 px-5 py-3">
            <h3 className="text-sm font-semibold text-white">Recent backup runs</h3>
            <CalendarClock className="h-4 w-4 text-slate-500" />
          </div>
          <div className="max-h-80 divide-y divide-slate-800/80 overflow-y-auto">
            {overview.recent_runs.length === 0 ? (
              <p className="px-5 py-6 text-xs text-slate-500">No backup runs yet.</p>
            ) : overview.recent_runs.map((run) => (
              <div key={run.id} className="px-5 py-3 text-xs">
                <div className="flex items-center justify-between gap-2">
                  <span className="truncate font-medium text-slate-200">{run.full_name || "Repository"}</span>
                  <span className={`flex shrink-0 items-center gap-1 ${runStatusClass(run.status)}`}>
                    {run.status === "completed" ? <CheckCircle2 className="h-3.5 w-3.5" /> : run.status === "failed" ? <XCircle className="h-3.5 w-3.5" /> : <LoaderCircle className="h-3.5 w-3.5 animate-spin" />}
                    {run.status}
                  </span>
                </div>
                <p className="mt-1 text-slate-500">
                  {relativeTime(run.completed_at || run.created_at)}{run.size_bytes ? ` · ${formatBytes(run.size_bytes)}` : ""}
                </p>
                {run.error_message && <p className="mt-1 break-words text-rose-300">{run.error_message}</p>}
              </div>
            ))}
          </div>
        </section>
      </div>
    </div>
  );
}
