"use client";

import React, { useEffect, useState } from "react";
import { AlertCircle, FolderPlus, GitBranch, LoaderCircle, Lock, RefreshCw, RotateCcw, X } from "lucide-react";
import {
  buttonPrimary,
  buttonSecondary,
  errorMessage,
  formatBytes,
  githubAPI,
  type GitHubBackupRun,
  type GitHubInstallation,
  type GitHubRepository,
  type GitHubRestoreRun,
} from "./api";

type Mode = "new" | "existing";

function defaultName(source: GitHubRepository): string {
  const name = source.full_name.split("/")[1] || "repository";
  const date = new Date().toISOString().slice(0, 10).replace(/-/g, "");
  return `${name}-restore-${date}`.slice(0, 100);
}

const validName = (name: string) => /^[A-Za-z0-9._-]{1,100}$/.test(name) && name !== "." && name !== ".." && !name.toLowerCase().endsWith(".git");

/** Picks a snapshot and a destination (new or existing empty repository) and queues the restore. */
export default function RestoreModal({
  token,
  installation,
  installations,
  source,
  snapshots,
  initialRunID,
  inventories,
  loadingInventory,
  loading,
  inventoryErrors,
  onLoadInventory,
  onClose,
  onRestored,
}: {
  token: string;
  installation: GitHubInstallation;
  installations: GitHubInstallation[];
  source: GitHubRepository;
  snapshots: GitHubBackupRun[];
  initialRunID?: string;
  inventories: Record<string, { repositories: GitHubRepository[]; fullInventory: boolean }>;
  loadingInventory: Record<string, boolean>;
  loading: boolean;
  inventoryErrors: Record<string, string>;
  onLoadInventory: (installation: GitHubInstallation) => void;
  onClose: () => void;
  onRestored: (destinationID: string, message: string, created?: GitHubRepository) => void;
}) {
  const [runID, setRunID] = useState(initialRunID || snapshots[0]?.id || "");
  const [mode, setMode] = useState<Mode>(installation.account_type === "Organization" ? "new" : "existing");
  const [name, setName] = useState(() => defaultName(source));
  const [makePrivate, setMakePrivate] = useState(true);
  const [targetID, setTargetID] = useState("");
  const [destinationID, setDestinationID] = useState(installation.id);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !submitting) onClose();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, submitting]);

  const destination = installations.find((candidate) => candidate.id === destinationID);
  const canCreateRepository = destination?.account_type === "Organization";
  const effectiveMode = canCreateRepository ? mode : "existing";
  const inventory = inventories[destinationID];
  const inventoryLoading = Boolean(loadingInventory[destinationID]);
  const targets = (inventory?.repositories || []).filter((repository) => repository.id !== source.id);
  const target = targets.find((repository) => repository.id === targetID);
  const eligibleTarget = target && target.size_kb === 0 && (!source.private || target.private);
  const isPrivate = source.private || makePrivate;
  const destinationAvailable = destination?.status === "active" && !destination.plan_paused && Boolean(inventory);
  const canSubmit = snapshots.some((run) => run.id === runID) && !submitting && !loading && !inventoryLoading
    && !installation.plan_paused && destinationAvailable && (effectiveMode === "new" ? validName(name.trim()) : Boolean(eligibleTarget));

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    if (!canSubmit) return;
    setSubmitting(true);
    setError("");
    const base = `/github/installations/${installation.id}/backups/${runID}`;
    try {
      if (effectiveMode === "new") {
        const result = await githubAPI<{ repository: GitHubRepository; restore: GitHubRestoreRun }>(token, `${base}/restore-to-new`, {
          method: "POST",
          body: JSON.stringify({ name: name.trim(), private: isPrivate, target_installation_id: destinationID }),
        }, "Could not create the repository");
        onRestored(destinationID, `Created ${result.repository.full_name} and queued the restore.`, result.repository);
      } else {
        await githubAPI(token, `${base}/restore`, {
          method: "POST",
          body: JSON.stringify({ target_repository_id: targetID }),
        }, "Could not queue repository restore");
        onRestored(destinationID, `Restore into ${target?.full_name || "the selected repository"} queued.`);
      }
    } catch (submitError) {
      setError(errorMessage(submitError, "Could not queue repository restore"));
      setSubmitting(false);
    }
  };

  const modeButton = (value: Mode, icon: React.ReactNode, title: string, description: string) => (
    <button
      type="button"
      disabled={submitting}
      onClick={() => setMode(value)}
      className={`flex flex-1 cursor-pointer items-start gap-2.5 rounded-lg border p-3 text-left transition ${
        effectiveMode === value ? "border-indigo-500 bg-indigo-500/10" : "border-slate-700 hover:border-slate-500 hover:bg-slate-800/50"
      }`}
    >
      <span className={effectiveMode === value ? "text-indigo-300" : "text-slate-400"}>{icon}</span>
      <span>
        <span className="block text-sm font-medium text-white">{title}</span>
        <span className="mt-0.5 block text-[11px] text-slate-400">{description}</span>
      </span>
    </button>
  );

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-slate-950/80 p-4 backdrop-blur-sm" onMouseDown={() => !submitting && onClose()}>
      <form
        onSubmit={submit}
        onMouseDown={(event) => event.stopPropagation()}
        role="dialog"
        aria-modal="true"
        aria-labelledby="restore-modal-title"
        className="w-full max-w-lg rounded-xl border border-slate-700 bg-slate-900 shadow-2xl"
      >
        <div className="flex items-start justify-between gap-3 border-b border-slate-800 px-5 py-4">
          <div>
            <h3 id="restore-modal-title" className="flex items-center gap-2 font-semibold text-white">
              <RotateCcw className="h-4 w-4 text-sky-400" /> Restore repository
            </h3>
            <p className="mt-0.5 flex items-center gap-1 text-xs text-slate-400">
              {source.private && <Lock className="h-3 w-3" />} {source.full_name}
            </p>
          </div>
          <button type="button" onClick={onClose} disabled={submitting} className="cursor-pointer rounded-md p-1 text-slate-400 hover:bg-slate-800 hover:text-white" aria-label="Close">
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="space-y-5 px-5 py-4">
          <label className="block">
            <span className="mb-1.5 block text-xs font-medium text-slate-300">Snapshot</span>
            <select
              value={runID}
              disabled={submitting}
              onChange={(event) => setRunID(event.target.value)}
              className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-200 outline-none focus:border-indigo-500"
            >
              {snapshots.map((run, index) => (
                <option key={run.id} value={run.id}>
                  {new Date(run.completed_at || run.created_at).toLocaleString()}
                  {run.size_bytes ? ` · ${formatBytes(run.size_bytes)}` : ""}
                  {index === 0 ? " · latest" : ""}
                </option>
              ))}
            </select>
          </label>

          <label className="block">
            <span className="mb-1.5 block text-xs font-medium text-slate-300">Destination account / organization</span>
            <select
              value={destinationID}
              disabled={submitting}
              onChange={(event) => {
                setDestinationID(event.target.value);
                setTargetID("");
                setError("");
              }}
              className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-200 outline-none focus:border-indigo-500"
            >
              {installations.map((candidate) => (
                <option key={candidate.id} value={candidate.id} disabled={candidate.plan_paused || candidate.status !== "active"}>
                  {candidate.account_login}{candidate.id === installation.id ? " (source)" : ""}{candidate.plan_paused ? " (unavailable)" : ""}
                </option>
              ))}
            </select>
          </label>
          <p className="text-[11px] text-slate-500">
            The backup is read from the source account&apos;s configured archive storage. The destination needs GitHub App access, but does not need archive storage configured.
          </p>

          <div>
            <span className="mb-1.5 block text-xs font-medium text-slate-300">Destination</span>
            <div className="flex flex-col gap-2 sm:flex-row">
              {canCreateRepository && modeButton("new", <FolderPlus className="mt-0.5 h-4 w-4" />, "Create new repository", `Vault Backup creates it under ${destination?.account_login || "the selected account"}`)}
              {modeButton("existing", <GitBranch className="mt-0.5 h-4 w-4" />, "Use existing repository", "Must be empty and accessible to the App")}
            </div>
          </div>

          {!canCreateRepository && (
            <p className="rounded-lg border border-sky-500/20 bg-sky-500/10 p-3 text-xs text-sky-200">
              Personal accounts support restores into existing empty repositories. Create one on GitHub under {destination?.account_login},
              without a README, licence or .gitignore, grant the Vault Backup App access, then refresh the list below.
              {" "}<a href="https://github.com/new" target="_blank" rel="noopener noreferrer" className="font-semibold underline">Create an empty repository on GitHub</a>.
              {source.private && " Choose a private repository because the source is private."}
            </p>
          )}

          {effectiveMode === "new" ? (
            <div className="space-y-3">
              <label className="block">
                <span className="mb-1.5 block text-xs font-medium text-slate-300">Repository name</span>
                <div className="flex items-center rounded-lg border border-slate-700 bg-slate-950 focus-within:border-indigo-500">
                  <span className="pl-3 text-sm text-slate-500">{destination?.account_login}/</span>
                  <input
                    value={name}
                    disabled={submitting}
                    onChange={(event) => setName(event.target.value)}
                    autoFocus
                    className="min-w-0 flex-1 bg-transparent py-2 pr-3 text-sm text-white outline-none"
                  />
                </div>
                {name.trim() !== "" && !validName(name.trim()) && (
                  <span className="mt-1 block text-[11px] text-rose-300">Use letters, numbers, &apos;-&apos;, &apos;_&apos; or &apos;.&apos; (max 100 characters).</span>
                )}
              </label>
              <label className="flex cursor-pointer items-center gap-2 text-xs text-slate-300">
                <input
                  type="checkbox"
                  checked={isPrivate}
                  disabled={source.private || submitting}
                  onChange={(event) => setMakePrivate(event.target.checked)}
                  className="h-4 w-4 rounded border-slate-600 bg-slate-950 text-indigo-500"
                />
                Private repository
                {source.private && <span className="text-slate-500">(required: the source is private)</span>}
              </label>
              <p className="text-[11px] text-slate-500">
                Requires the GitHub App to have <span className="text-slate-300">Administration: Read &amp; write</span>. If the App only has access to
                selected repositories, add the new repository to it on GitHub when prompted.
              </p>
            </div>
          ) : (
            <div className="space-y-2">
              <select
                value={eligibleTarget ? targetID : ""}
                disabled={submitting || inventoryLoading || loading || !destinationAvailable}
                onChange={(event) => setTargetID(event.target.value)}
                className="w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-200 outline-none focus:border-indigo-500"
              >
                <option value="">Choose an empty repository</option>
                {targets.map((target) => (
                  <option key={target.id} value={target.id} disabled={target.size_kb > 0 || (source.private && !target.private)}>
                    {target.full_name}{target.size_kb > 0 ? " (has content)" : source.private && !target.private ? " (public: source is private)" : " (empty)"}
                  </option>
                ))}
              </select>
              <button type="button" onClick={() => destination && onLoadInventory(destination)} disabled={submitting || inventoryLoading || loading || !destinationAvailable} className={buttonSecondary}>
                <RefreshCw className={`h-3.5 w-3.5 ${inventoryLoading ? "animate-spin" : ""}`} />
                {inventoryLoading ? "Loading..." : inventory?.fullInventory ? "Refresh repositories" : "Load all repositories"}
              </button>
              <p className="text-[11px] text-slate-500">
                Restores never overwrite history, so repositories with content can&apos;t be chosen. Create an empty one on GitHub
                (no README or licence), give the App access, then reload repositories.
                {source.private && " A private source can only be restored into a private repository."}
              </p>
            </div>
          )}

          {(error || inventoryErrors[destinationID] || !destinationAvailable) && (
            <div className="flex items-start gap-2 rounded-lg border border-rose-500/30 bg-rose-500/10 p-3 text-xs text-rose-300">
              <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" />
              <span className="break-words">{error || inventoryErrors[destinationID] || "This destination is unavailable. Choose an active connection."}</span>
            </div>
          )}
        </div>

        <div className="flex justify-end gap-2 border-t border-slate-800 px-5 py-3">
          <button type="button" onClick={onClose} disabled={submitting} className={buttonSecondary}>Cancel</button>
          <button type="submit" disabled={!canSubmit} className={buttonPrimary}>
            {submitting ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <RotateCcw className="h-3.5 w-3.5" />}
            {effectiveMode === "new" ? "Create & restore" : "Restore"}
          </button>
        </div>
      </form>
    </div>
  );
}
