"use client";

import React, { useCallback, useEffect, useRef, useState } from "react";
import { AlertCircle, CheckCircle2, ChevronDown, GitBranch, History, LoaderCircle, Lock, Play, RefreshCw, RotateCcw, Save, Search, Settings } from "lucide-react";
import RestoreModal from "./RestoreModal";
import BulkRestoreModal from "./BulkRestoreModal";
import BackupIntervalSettings from "./BackupIntervalSettings";
import {
  APIError,
  buttonPrimary,
  buttonSecondary,
  errorMessage,
  formatBytes,
  githubAPI,
  planPausedMessage,
  relativeTime,
  runStatusClass,
  type GitHubBackupRun,
  type GitHubInstallation,
  type GitHubRepository,
  type GitHubRestoreRun,
  type GitHubStorageDestination,
} from "./api";

interface InstallationState {
  repositories: GitHubRepository[];
  selectedIDs: number[];
  fullInventory: boolean;
  storageConfigured: boolean;
  backups: GitHubBackupRun[];
  restores: GitHubRestoreRun[];
}

async function fetchAll(token: string) {
  const interval = await githubAPI<{ backup_interval: string }>(token, "/organization/backup-interval", {}, "Could not load workspace backup interval");
  const all = (await githubAPI<GitHubInstallation[] | null>(token, "/github/installations", {}, "Could not load GitHub connections")) ?? [];
  const active = all.filter((installation) => installation.status === "active");
  const loaded = await Promise.all(active.map(async (installation) => {
    const base = `/github/installations/${installation.id}`;
    const [repositories, storage, backups, restores] = await Promise.all([
      githubAPI<GitHubRepository[]>(token, `${base}/repositories/selected`, {}, "Could not load selected repositories"),
      githubAPI<GitHubStorageDestination>(token, `${base}/storage`, {}, "Could not load storage destination"),
      githubAPI<GitHubBackupRun[]>(token, `${base}/backups`, {}, "Could not load backup history"),
      githubAPI<GitHubRestoreRun[]>(token, `${base}/restores`, {}, "Could not load restore history"),
    ]);
    const item: InstallationState = {
      repositories: repositories ?? [],
      selectedIDs: (repositories ?? []).map((repository) => repository.github_repo_id),
      fullInventory: false,
      storageConfigured: storage.configured,
      backups: backups ?? [],
      restores: restores ?? [],
    };
    return [installation.id, item] as const;
  }));
  return { active, state: Object.fromEntries(loaded), interval: interval.backup_interval };
}

/** Repository selection, on-demand backups, run history and restores for every connected GitHub account. */
export default function GitHubRepositories({
  token,
  canManage,
  onOpenSettings,
}: {
  token: string;
  canManage: boolean;
  onOpenSettings: () => void;
}) {
  const [installations, setInstallations] = useState<GitHubInstallation[]>([]);
  const [state, setState] = useState<Record<string, InstallationState>>({});
  const [loading, setLoading] = useState(true);
  const [busyID, setBusyID] = useState<string | null>(null);
  const [inventoryLoading, setInventoryLoading] = useState<Record<string, boolean>>({});
  const [inventoryErrors, setInventoryErrors] = useState<Record<string, string>>({});
  const inventoryRequests = useRef(new Set<string>());
  const [filter, setFilter] = useState("");
  const [restoreDialog, setRestoreDialog] = useState<{ installationID: string; repositoryID: string; runID?: string } | null>(null);
  const [bulkRestoreOpen, setBulkRestoreOpen] = useState(false);
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  // Names of restore targets created here, which may not be in the selected-only list.
  const [createdNames, setCreatedNames] = useState<Record<string, string>>({});
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [workspaceInterval, setWorkspaceInterval] = useState("");

  const patch = (installationID: string, update: Partial<InstallationState>) =>
    setState((current) => ({ ...current, [installationID]: { ...current[installationID], ...update } }));

  const loadRuns = useCallback(async (installationID: string) => {
    const [backups, restores] = await Promise.all([
      githubAPI<GitHubBackupRun[]>(token, `/github/installations/${installationID}/backups`, {}, "Could not load backup history"),
      githubAPI<GitHubRestoreRun[]>(token, `/github/installations/${installationID}/restores`, {}, "Could not load restore history"),
    ]);
    setState((current) => ({ ...current, [installationID]: { ...current[installationID], backups: backups ?? [], restores: restores ?? [] } }));
  }, [token]);

  const apply = useCallback((request: Promise<{ active: GitHubInstallation[]; state: Record<string, InstallationState>; interval: string }>) => request
    .then((data) => {
      setInstallations(data.active);
      setState(data.state);
      setWorkspaceInterval(data.interval);
      setError("");
    })
    .catch((loadError: unknown) => setError(errorMessage(loadError, "Could not load repositories")))
    .finally(() => setLoading(false)), []);

  const load = useCallback(() => apply(fetchAll(token)), [token, apply]);

  const refreshIntervals = async () => {
    try {
      const data = await fetchAll(token);
      setWorkspaceInterval(data.interval);
      setState((current) => Object.fromEntries(Object.entries(current).map(([id, item]) => {
        const refreshed = new Map(data.state[id]?.repositories.map((repository) => [repository.id, repository]));
        return [id, { ...item, repositories: item.repositories.map((repository) => refreshed.get(repository.id) ?? repository) }];
      })));
    } catch (refreshError) {
      setError(errorMessage(refreshError, "Could not refresh backup intervals"));
    }
  };

  useEffect(() => {
    if (token) void apply(fetchAll(token));
  }, [token, apply]);

  const refresh = () => {
    setLoading(true);
    void load();
  };

  const loadInventory = async (installation: GitHubInstallation) => {
    if (installation.plan_paused || inventoryRequests.current.has(installation.id)) return;
    inventoryRequests.current.add(installation.id);
    setInventoryLoading((current) => ({ ...current, [installation.id]: true }));
    setInventoryErrors((current) => ({ ...current, [installation.id]: "" }));
    setError("");
    try {
      const repositories = (await githubAPI<GitHubRepository[] | null>(token, `/github/installations/${installation.id}/repositories`, {}, "Could not load GitHub repositories")) ?? [];
      setState((current) => ({
        ...current,
        [installation.id]: { ...current[installation.id], repositories, fullInventory: true },
      }));
    } catch (inventoryError) {
      if (inventoryError instanceof APIError && inventoryError.status === 410) void load();
      setError(errorMessage(inventoryError, "Could not load GitHub repositories"));
      setInventoryErrors((current) => ({ ...current, [installation.id]: errorMessage(inventoryError, "Could not load GitHub repositories") }));
    } finally {
      inventoryRequests.current.delete(installation.id);
      setInventoryLoading((current) => ({ ...current, [installation.id]: false }));
    }
  };

  const toggle = (installationID: string, githubRepoID: number) => {
    const current = state[installationID]?.selectedIDs || [];
    patch(installationID, {
      selectedIDs: current.includes(githubRepoID) ? current.filter((id) => id !== githubRepoID) : [...current, githubRepoID],
    });
  };

  const saveSelection = async (installationID: string) => {
    setBusyID(`selection:${installationID}`);
    setError("");
    setNotice("");
    const selectedIDs = state[installationID]?.selectedIDs || [];
    try {
      const data = await githubAPI<{ selected: number }>(token, `/github/installations/${installationID}/repositories/selection`, {
        method: "PUT",
        body: JSON.stringify({ repository_ids: selectedIDs }),
      }, "Could not save repository selection");
      await load();
      setNotice(`Saved: ${data.selected} repository(ies) selected.${state[installationID]?.storageConfigured ? "" : " Configure archive storage in Organization Settings to start daily backups."}`);
    } catch (saveError) {
      setError(errorMessage(saveError, "Could not save repository selection"));
    } finally {
      setBusyID(null);
    }
  };

  const backUpNow = async (installationID: string, repository: GitHubRepository) => {
    setBusyID(`backup:${repository.id}`);
    setError("");
    setNotice("");
    try {
      await githubAPI(token, `/github/installations/${installationID}/repositories/${repository.id}/backups`, { method: "POST" }, "Could not queue backup");
      setNotice(`Backup of ${repository.full_name} queued.`);
      await loadRuns(installationID);
    } catch (backupError) {
      setError(errorMessage(backupError, "Could not queue backup"));
    } finally {
      setBusyID(null);
    }
  };

  const onRestored = async (installationID: string, destinationID: string, message: string, created?: GitHubRepository) => {
    setRestoreDialog(null);
    setError("");
    setNotice(message + " Progress appears under Restore history.");
    setExpanded((current) => ({ ...current, [`restores:${installationID}`]: true, [`restores:${destinationID}`]: true }));
    if (created) {
      setCreatedNames((current) => ({ ...current, [created.id]: created.full_name }));
      setState((current) => {
        const item = current[destinationID];
        if (!item?.fullInventory || item.repositories.some((repository) => repository.id === created.id)) return current;
        return { ...current, [destinationID]: { ...item, repositories: [...item.repositories, { ...created, backup_enabled: false }] } };
      });
    }
    try {
      await Promise.all([...new Set([installationID, destinationID])].map(loadRuns));
    } catch (runsError) {
      setError(errorMessage(runsError, "Could not refresh restore history"));
    }
  };

  const toggleSection = (key: string) => setExpanded((current) => ({ ...current, [key]: !current[key] }));

  const needle = filter.trim().toLowerCase();
  const busy = busyID !== null || Object.values(inventoryLoading).some(Boolean);

  return (
    <div className="space-y-5">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold text-white">Repositories &amp; backups</h2>
          <p className="mt-0.5 text-xs text-slate-500">Choose what to protect, run a backup now, or restore a snapshot into a new repository.</p>
          <p className="mt-1 text-xs text-slate-500">Select the repositories you want to back up. Existing snapshots remain available after deselection.</p>
        </div>
        <div className="flex items-center gap-2">
          {canManage && <button onClick={() => setBulkRestoreOpen(true)} disabled={loading} className={buttonSecondary}><RotateCcw className="h-3.5 w-3.5" />Bulk restore</button>}
          <label className="relative">
            <Search className="pointer-events-none absolute left-2.5 top-2.5 h-3.5 w-3.5 text-slate-500" />
            <input
              value={filter}
              onChange={(event) => setFilter(event.target.value)}
              placeholder="Filter repositories"
              className="w-56 rounded-lg border border-slate-700 bg-slate-950 py-2 pl-8 pr-3 text-xs text-white outline-none focus:border-indigo-500"
            />
          </label>
          <button onClick={refresh} disabled={loading} className={buttonSecondary} title="Refresh">
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </button>
        </div>
      </div>

      {!loading && workspaceInterval && (
        <div className="rounded-xl border border-slate-800 bg-slate-900/40 p-4 space-y-2">
          <BackupIntervalSettings
            key={workspaceInterval}
            token={token}
            path="/organization/backup-interval"
            initialInterval={workspaceInterval}
            canManage={canManage}
            label="Workspace backup interval"
            onSaved={(interval) => {
              setWorkspaceInterval(interval);
              void refreshIntervals();
            }}
          />
          <p className="text-xs text-slate-500">Use 1d for one day, 24h for 24 hours, or 1m for one minute. Repository overrides take precedence. Changing an interval schedules the next backup from now.</p>
        </div>
      )}

      {(error || notice) && (
        <div className={`flex items-start gap-2 rounded-lg border p-3 text-xs ${
          error ? "border-rose-500/30 bg-rose-500/10 text-rose-300" : "border-emerald-500/30 bg-emerald-500/10 text-emerald-300"
        }`}>
          {error ? <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" /> : <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0" />}
          <span>{error || notice}</span>
        </div>
      )}

      {loading && installations.length === 0 ? (
        <div className="flex items-center justify-center gap-2 rounded-xl border border-slate-800 bg-slate-900/40 p-10 text-sm text-slate-400">
          <LoaderCircle className="h-4 w-4 animate-spin" /> Loading repositories...
        </div>
      ) : installations.length === 0 ? (
        <div className="rounded-xl border border-dashed border-slate-700 bg-slate-900/30 p-10 text-center">
          <GitBranch className="mx-auto h-8 w-8 text-slate-600" />
          <p className="mt-3 text-sm font-medium text-slate-300">No GitHub accounts connected</p>
          <p className="mt-1 text-xs text-slate-500">Connect GitHub and configure archive storage in Organization Settings.</p>
          <button onClick={onOpenSettings} className={`${buttonPrimary} mt-4`}>
            <Settings className="h-3.5 w-3.5" /> Open Organization Settings
          </button>
        </div>
      ) : (
        installations.map((installation) => {
          const item = state[installation.id];
          if (!item) return null;
          const paused = Boolean(installation.plan_paused);
          const manage = canManage && !paused;
          const repositoryByID = new Map(item.repositories.map((repository) => [repository.id, repository]));
          const completedByRepository = new Map<string, GitHubBackupRun[]>();
          for (const run of item.backups) {
            if (run.status !== "completed") continue;
            completedByRepository.set(run.repository_id, [...(completedByRepository.get(run.repository_id) || []), run]);
          }
          const backupsOpen = expanded[`backups:${installation.id}`] ?? false;
          const restoresOpen = expanded[`restores:${installation.id}`] ?? false;
          const activeRestores = item.restores.filter((run) => run.status === "pending" || run.status === "running").length;
          const failedBackups = item.backups.filter((run) => run.status === "failed").length;
          const visible = item.repositories.filter((repository) => repository.full_name.toLowerCase().includes(needle));
          return (
            <article key={installation.id} className="overflow-hidden rounded-xl border border-slate-800 bg-slate-900/40">
              <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-800 px-5 py-4">
                <div>
                  <h3 className="flex items-center gap-2 font-semibold text-white">
                    {installation.account_login}
                    {paused && <span className="rounded-full bg-fuchsia-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase text-fuchsia-300">Unavailable</span>}
                  </h3>
                  <p className="mt-0.5 text-xs text-slate-500">
                    {item.fullInventory
                      ? `${item.repositories.length} repositories · ${item.selectedIDs.length} selected`
                      : `${item.selectedIDs.length} protected repository(ies) shown · load all to add more`}
                  </p>
                </div>
                <div className="flex flex-wrap gap-2">
                  <button onClick={() => void loadInventory(installation)} disabled={busy || paused} className={buttonSecondary}>
                    <RefreshCw className={`h-3.5 w-3.5 ${inventoryLoading[installation.id] ? "animate-spin" : ""}`} />
                    {inventoryLoading[installation.id] ? "Loading..." : item.fullInventory ? "Refresh repositories" : "Load all repositories"}
                  </button>
                  {manage && (
                    <button onClick={() => void saveSelection(installation.id)} disabled={busy} className={buttonPrimary}>
                      {busyID === `selection:${installation.id}` ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
                      Save selection
                    </button>
                  )}
                </div>
              </div>

              {paused && (
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-fuchsia-500/20 bg-fuchsia-500/5 px-5 py-2.5 text-xs text-fuchsia-200">
                  <span>{planPausedMessage}</span>
                  <button onClick={onOpenSettings} className="cursor-pointer font-semibold underline underline-offset-2 hover:text-white">
                    Manage connections
                  </button>
                </div>
              )}

              {!item.storageConfigured && !paused && (
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-amber-500/20 bg-amber-500/5 px-5 py-2.5 text-xs text-amber-200">
                  <span>No archive storage configured: backups for {installation.account_login} won&apos;t run until storage is set up.</span>
                  <button onClick={onOpenSettings} className="cursor-pointer font-semibold underline underline-offset-2 hover:text-white">
                    Configure storage
                  </button>
                </div>
              )}

              <div className="max-h-[26rem] divide-y divide-slate-800/80 overflow-y-auto">
                {visible.map((repository) => (
                  <div key={repository.github_repo_id} className="flex items-center gap-3 px-5 py-3 transition hover:bg-slate-800/40">
                    <input
                      aria-label={`Back up ${repository.full_name}`}
                      type="checkbox"
                      checked={item.selectedIDs.includes(repository.github_repo_id)}
                      onChange={() => toggle(installation.id, repository.github_repo_id)}
                      disabled={!manage}
                      className="h-4 w-4 cursor-pointer rounded border-slate-600 bg-slate-950 text-indigo-500 focus:ring-indigo-500"
                    />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5 truncate text-sm font-medium text-slate-200">
                        {repository.private && <Lock className="h-3 w-3 shrink-0 text-slate-500" />}
                        {repository.full_name}
                      </div>
                      <div className="mt-0.5 text-[11px] text-slate-500">
                        {repository.default_branch || "no default branch"} · {Math.max(1, Math.round(repository.size_kb / 1024))} MB
                        {repository.archived ? " · Archived" : ""}
                        {repository.repository_plan_paused ? " · Unavailable" : ""}
                        {repository.backup_enabled ? ` · Last backup ${relativeTime(repository.last_backup_at)}` : ""}
                        {repository.backup_enabled && !repository.repository_plan_paused && repository.next_backup_at && item.storageConfigured ? ` · Next ${relativeTime(repository.next_backup_at)}` : ""}
                      </div>
                      <div className="mt-2">
                        <BackupIntervalSettings
                          key={`${repository.id}:${repository.backup_interval}:${workspaceInterval}`}
                          token={token}
                          path={`/github/installations/${installation.id}/repositories/${repository.id}/backup-interval`}
                          initialInterval={repository.backup_interval || ""}
                          workspaceInterval={workspaceInterval}
                          canManage={manage}
                          label={`Backup interval for ${repository.full_name}`}
                          onSaved={(interval) => {
                            setState((current) => ({
                              ...current,
                              [installation.id]: {
                                ...current[installation.id],
                                repositories: current[installation.id].repositories.map((item) => item.id === repository.id ? { ...item, backup_interval: interval } : item),
                              },
                            }));
                            void refreshIntervals();
                          }}
                        />
                      </div>
                    </div>
                    {repository.backup_enabled && (
                      <button
                        onClick={() => void backUpNow(installation.id, repository)}
                        disabled={!item.storageConfigured || busy || paused || repository.repository_plan_paused}
                        title={paused ? planPausedMessage : repository.repository_plan_paused ? "Repository is unavailable." : item.storageConfigured ? undefined : "Configure archive storage first"}
                        className={buttonSecondary}
                      >
                        {busyID === `backup:${repository.id}` ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <Play className="h-3.5 w-3.5" />}
                        Back up now
                      </button>
                    )}
                    {manage && (repository.backup_enabled || completedByRepository.has(repository.id)) && (
                      <button
                        onClick={() => setRestoreDialog({ installationID: installation.id, repositoryID: repository.id })}
                        disabled={!completedByRepository.has(repository.id) || busy}
                        title={completedByRepository.has(repository.id) ? "Restore a snapshot of this repository" : "No completed backup to restore yet"}
                        className={buttonSecondary}
                      >
                        <RotateCcw className="h-3.5 w-3.5" />
                        Restore
                      </button>
                    )}
                  </div>
                ))}
                {visible.length === 0 && (
                  <p className="p-6 text-center text-xs text-slate-500">
                    {needle
                      ? "No repositories match the filter."
                      : item.fullInventory
                        ? "No repositories are available to this installation."
                        : "No repositories are protected yet. Use Load all repositories to choose some."}
                  </p>
                )}
              </div>

              {item.backups.length > 0 && (
                <div className="border-t border-slate-800">
                  <button
                    onClick={() => toggleSection(`backups:${installation.id}`)}
                    aria-expanded={backupsOpen}
                    className="flex w-full cursor-pointer items-center gap-2 px-5 py-3 text-left text-sm font-semibold text-white transition hover:bg-slate-800/40"
                  >
                    <History className="h-4 w-4 text-slate-400" /> Backup history
                    <span className="rounded-full bg-slate-800 px-2 py-0.5 text-[11px] font-medium text-slate-300">{item.backups.length}</span>
                    {failedBackups > 0 && <span className="rounded-full bg-rose-500/15 px-2 py-0.5 text-[11px] font-medium text-rose-300">{failedBackups} failed</span>}
                    <ChevronDown className={`ml-auto h-4 w-4 text-slate-400 transition-transform ${backupsOpen ? "rotate-180" : ""}`} />
                  </button>
                  {backupsOpen && (
                    <div className="space-y-2 px-5 pb-5">
                      {item.backups.map((run) => {
                        const repository = repositoryByID.get(run.repository_id);
                        return (
                          <div key={run.id} className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-lg bg-slate-950/60 px-3 py-2 text-xs">
                            <span className="min-w-0 flex-1 text-slate-300">
                              {repository?.full_name || "Repository"} · {new Date(run.created_at).toLocaleString()}
                            </span>
                            <span className={runStatusClass(run.status)}>
                              {run.status}{run.size_bytes ? ` · ${formatBytes(run.size_bytes)}` : ""}
                            </span>
                            {run.status === "completed" && manage && repository && (
                              <button
                                onClick={() => setRestoreDialog({ installationID: installation.id, repositoryID: run.repository_id, runID: run.id })}
                                disabled={busy}
                                className="inline-flex cursor-pointer items-center gap-1 rounded-md border border-sky-500/40 px-2 py-1 text-[11px] font-medium text-sky-300 transition hover:bg-sky-500/10 disabled:cursor-not-allowed disabled:opacity-50"
                              >
                                <RotateCcw className="h-3 w-3" /> Restore
                              </button>
                            )}
                            {run.error_message && <p className="w-full break-words text-rose-300">{run.error_message}</p>}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </div>
              )}

              {item.restores.length > 0 && (
                <div className="border-t border-slate-800">
                  <button
                    onClick={() => toggleSection(`restores:${installation.id}`)}
                    aria-expanded={restoresOpen}
                    className="flex w-full cursor-pointer items-center gap-2 px-5 py-3 text-left text-sm font-semibold text-white transition hover:bg-slate-800/40"
                  >
                    <RotateCcw className="h-4 w-4 text-slate-400" /> Restore history
                    <span className="rounded-full bg-slate-800 px-2 py-0.5 text-[11px] font-medium text-slate-300">{item.restores.length}</span>
                    {activeRestores > 0 && <span className="rounded-full bg-sky-500/15 px-2 py-0.5 text-[11px] font-medium text-sky-300">{activeRestores} in progress</span>}
                    <ChevronDown className={`ml-auto h-4 w-4 text-slate-400 transition-transform ${restoresOpen ? "rotate-180" : ""}`} />
                  </button>
                  {restoresOpen && (
                    <div className="space-y-2 px-5 pb-5">
                      {item.restores.map((run) => (
                        <div key={run.id} className="flex flex-wrap items-center justify-between gap-2 rounded-lg bg-slate-950/60 px-3 py-2 text-xs">
                          <span className="text-slate-300">
                            {run.target_full_name || repositoryByID.get(run.target_repository_id)?.full_name || createdNames[run.target_repository_id] || "Destination repository"} · {new Date(run.created_at).toLocaleString()}
                          </span>
                          <span className={runStatusClass(run.status)}>{run.status}</span>
                          {run.error_message && <p className="w-full break-words text-rose-300">{run.error_message}</p>}
                        </div>
                      ))}
                    </div>
                  )}
                </div>
              )}
            </article>
          );
        })
      )}

      {bulkRestoreOpen && <BulkRestoreModal token={token} installations={installations} onClose={() => { setBulkRestoreOpen(false); void load(); }} />}
      {restoreDialog && (() => {
        const installation = installations.find((candidate) => candidate.id === restoreDialog.installationID);
        const item = state[restoreDialog.installationID];
        const source = item?.repositories.find((repository) => repository.id === restoreDialog.repositoryID);
        const snapshots = item?.backups.filter((run) => run.repository_id === restoreDialog.repositoryID && run.status === "completed") || [];
        if (!installation || !item || !source || snapshots.length === 0) return null;
        return (
          <RestoreModal
            token={token}
            installation={installation}
            installations={installations}
            source={source}
            snapshots={snapshots}
            initialRunID={restoreDialog.runID}
            inventories={state}
            loadingInventory={inventoryLoading}
            loading={loading}
            inventoryErrors={inventoryErrors}
            onLoadInventory={(destination) => void loadInventory(destination)}
            onClose={() => setRestoreDialog(null)}
            onRestored={(destinationID, message, created) => void onRestored(installation.id, destinationID, message, created)}
          />
        );
      })()}

      <aside className="rounded-xl border border-amber-500/20 bg-amber-500/5 p-4 text-xs leading-relaxed text-amber-200/80">
        <strong className="font-semibold text-amber-200">Backup scope:</strong> selected repositories are snapshotted daily to your configured archive destination, including full Git history,
        Git LFS objects (when used) and repository settings metadata. Restore creates a new repository (or uses an existing empty one) and pushes branches, tags and LFS objects, then sets the original default branch.
        Repository settings are not recreated, and GitHub never exposes repository secrets to Apps, so secrets are not backed up.
      </aside>
    </div>
  );
}
