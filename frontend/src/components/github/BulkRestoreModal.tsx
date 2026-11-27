"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { AlertCircle, LoaderCircle, RefreshCw, RotateCcw, X } from "lucide-react";
import { buttonPrimary, buttonSecondary, errorMessage, githubAPI, runStatusClass, type GitHubInstallation, type GitHubRestoreRun } from "./api";

interface Candidate {
  repository_id: string;
  installation_id: string;
  full_name: string;
  backup_run_id: string;
  snapshot_at: string;
  can_restore: boolean;
  unavailable_reason?: string;
}

interface BulkItem extends GitHubRestoreRun {
  source_full_name: string;
  bulk_target_full_name: string;
}

interface Batch {
  id: string;
  created_at: string;
  items: BulkItem[];
}

const limit = 100;
const active = (batch: Batch) => batch.items.some((item) => item.status === "pending" || item.status === "running");
const validName = (name: string) => /^[A-Za-z0-9._-]{1,100}$/.test(name) && name !== "." && name !== ".." && !name.toLowerCase().endsWith(".git");

export default function BulkRestoreModal({ token, installations, onClose }: {
  token: string;
  installations: GitHubInstallation[];
  onClose: () => void;
}) {
  const [candidates, setCandidates] = useState<Candidate[]>([]);
  const [batches, setBatches] = useState<Batch[]>([]);
  const [selected, setSelected] = useState<string[]>([]);
  const [destinationID, setDestinationID] = useState("");
  const [prefix, setPrefix] = useState("");
  const [suffix, setSuffix] = useState("-restored");
  const [filter, setFilter] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState("");
  const [progressError, setProgressError] = useState("");
  const [notice, setNotice] = useState("");
  const [expandedID, setExpandedID] = useState("");
  const request = useRef<{ fingerprint: string; id: string } | null>(null);
  const destinations = installations.filter((item) => item.account_type === "Organization" && item.status === "active" && !item.plan_paused);
  const destination = destinations.find((item) => item.id === destinationID);
  const chosen = candidates.filter((item) => selected.includes(item.repository_id));
  const nameFor = (item: Candidate) => prefix + item.full_name.split("/").at(-1) + suffix;
  const names = chosen.map(nameFor);
  const invalidNames = names.some((name) => !validName(name));
  const duplicateNames = new Set(names.map((name) => name.toLowerCase())).size !== names.length;
  const visible = candidates.filter((item) => item.full_name.toLowerCase().includes(filter.trim().toLowerCase()));
  const visibleIDs = visible.filter((item) => item.can_restore).map((item) => item.repository_id);
  const allVisibleSelected = visibleIDs.length > 0 && visibleIDs.every((id) => selected.includes(id));
  const selectionUnion = [...new Set([...selected, ...visibleIDs])];
  const canSubmit = !loading && !submitting && Boolean(destination) && chosen.length > 0 && chosen.length <= limit
    && chosen.every((item) => item.can_restore) && !invalidNames && !duplicateNames && confirmed;

  const loadData = useCallback(() => Promise.all([
    githubAPI<Candidate[]>(token, "/github/bulk-restore-candidates"),
    githubAPI<Batch[]>(token, "/github/bulk-restores"),
  ]), [token]);
  const apply = useCallback((pending: ReturnType<typeof loadData>) => pending
    .then(([repositories, history]) => {
      setCandidates(repositories);
      setBatches(history);
      setError("");
    }).catch((loadError: unknown) => {
      setError(errorMessage(loadError, "Could not load bulk restore data"));
    }).finally(() => setLoading(false)), []);
  const refresh = () => apply(loadData());

  useEffect(() => { void apply(loadData()); }, [loadData, apply]);
  const hasActive = batches.some(active);
  useEffect(() => {
    if (!hasActive) return;
    let stopped = false;
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      try {
        const history = await githubAPI<Batch[]>(token, "/github/bulk-restores");
        if (!stopped) { setBatches(history); setProgressError(""); }
      } catch (pollError) {
        if (!stopped) setProgressError(errorMessage(pollError, "Could not refresh bulk restore progress"));
      } finally {
        if (!stopped) timer = setTimeout(poll, 5000);
      }
    };
    timer = setTimeout(poll, 5000);
    return () => { stopped = true; clearTimeout(timer); };
  }, [token, hasActive]);

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => { if (event.key === "Escape" && !submitting) onClose(); };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [onClose, submitting]);

  const submit = async () => {
    if (!canSubmit || !destination) return;
    const payload = { repository_ids: [...selected].sort(), target_installation_id: destinationID, prefix, suffix };
    const fingerprint = JSON.stringify(payload);
    if (request.current?.fingerprint !== fingerprint) request.current = { fingerprint, id: crypto.randomUUID() };
    const requestID = request.current.id;
    setSubmitting(true);
    setError("");
    setNotice("");
    try {
      const batch = await githubAPI<Batch>(token, "/github/bulk-restores", {
        method: "POST", body: JSON.stringify({ ...payload, request_id: requestID }),
      }, "Could not queue bulk restore");
      setBatches((current) => [batch, ...current.filter((item) => item.id !== batch.id)].slice(0, 20));
      setExpandedID(batch.id);
      setSelected([]);
      setConfirmed(false);
      request.current = null;
      setNotice(`Queued ${batch.items.length} restores. You can close this dialog; jobs continue on the server.`);
    } catch (submitError) {
      setError(errorMessage(submitError, "Could not queue bulk restore") + " If the connection was interrupted, retry without changing the selection to safely retrieve the same batch.");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/75 p-3 backdrop-blur-sm">
      <div role="dialog" aria-modal="true" aria-labelledby="bulk-restore-title" className="flex max-h-[92vh] w-full max-w-5xl flex-col rounded-xl border border-slate-700 bg-slate-900 shadow-2xl">
        <div className="flex items-center justify-between border-b border-slate-800 p-5">
          <div>
            <h2 id="bulk-restore-title" className="text-lg font-semibold text-white">Bulk restore repositories</h2>
            <p className="mt-1 text-xs text-slate-400">Latest successful backup per repository. New private repositories in the same or another connected GitHub organization.</p>
          </div>
          <button aria-label="Close bulk restore" disabled={submitting} onClick={onClose} className={buttonSecondary}><X className="h-4 w-4" /></button>
        </div>
        <div className="space-y-5 overflow-y-auto p-5">
          {error && <p role="alert" className="flex gap-2 rounded-lg border border-rose-500/30 bg-rose-500/10 p-3 text-xs text-rose-300"><AlertCircle className="h-4 w-4 shrink-0" />{error}</p>}
          {progressError && <p role="alert" className="text-xs text-rose-300">{progressError}</p>}
          {notice && <p role="status" className="rounded-lg bg-emerald-500/10 p-3 text-xs text-emerald-300">{notice}</p>}
          <fieldset disabled={submitting || loading} className="space-y-4">
            <div className="grid gap-3 sm:grid-cols-3">
              <label className="text-xs text-slate-300">Destination organization
                <select aria-label="Destination organization" value={destinationID} onChange={(event) => { setDestinationID(event.target.value); setConfirmed(false); }} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 p-2 text-sm text-white">
                  <option value="">Choose organization</option>
                  {destinations.map((item) => <option key={item.id} value={item.id}>{item.account_login}</option>)}
                </select>
              </label>
              <label className="text-xs text-slate-300">Repository name prefix
                <input aria-label="Repository name prefix" maxLength={100} value={prefix} onChange={(event) => { setPrefix(event.target.value); setConfirmed(false); }} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 p-2 text-sm text-white" placeholder="Optional" />
              </label>
              <label className="text-xs text-slate-300">Repository name suffix
                <input aria-label="Repository name suffix" maxLength={100} value={suffix} onChange={(event) => { setSuffix(event.target.value); setConfirmed(false); }} className="mt-1 w-full rounded-lg border border-slate-700 bg-slate-950 p-2 text-sm text-white" />
              </label>
            </div>
            {destinations.length === 0 && <p className="text-xs text-amber-300">Connect an active GitHub organization in Organization Settings first.</p>}
            <div className="flex flex-wrap items-center justify-between gap-2">
              <input aria-label="Filter backed-up repositories" placeholder="Filter backed-up repositories" value={filter} onChange={(event) => setFilter(event.target.value)} className="w-64 rounded-lg border border-slate-700 bg-slate-950 p-2 text-xs text-white" />
              <div className="flex items-center gap-3 text-xs text-slate-400">
                <span>{selected.length} / {limit} selected</span>
                <button type="button" className={buttonSecondary} disabled={!allVisibleSelected && selectionUnion.length > limit} onClick={() => { setSelected(allVisibleSelected ? selected.filter((id) => !visibleIDs.includes(id)) : selectionUnion); setConfirmed(false); }}>{allVisibleSelected ? "Deselect visible" : "Select visible"}</button>
              </div>
            </div>
            <div className="max-h-72 overflow-auto rounded-lg border border-slate-800">
              <table className="w-full text-left text-xs">
                <thead className="sticky top-0 bg-slate-800 text-slate-300"><tr><th className="p-3">Select / source</th><th className="p-3">Latest snapshot</th><th className="p-3">Destination preview</th></tr></thead>
                <tbody>
                  {visible.map((item) => {
                    const checked = selected.includes(item.repository_id);
                    return <tr key={item.repository_id} className="border-t border-slate-800">
                      <td className="p-3"><label className="flex items-start gap-2 text-slate-200">
                        <input type="checkbox" aria-label={`Restore ${item.full_name}`} checked={checked} disabled={!item.can_restore || (!checked && selected.length >= limit)} onChange={() => { setSelected(checked ? selected.filter((id) => id !== item.repository_id) : [...selected, item.repository_id]); setConfirmed(false); }} />
                        <span>{item.full_name}{!item.can_restore && <span className="mt-1 block text-amber-300">{item.unavailable_reason}</span>}</span>
                      </label></td>
                      <td className="p-3 text-slate-400">{new Date(item.snapshot_at).toLocaleString()}</td>
                      <td className={`break-all p-3 ${validName(nameFor(item)) ? "text-slate-300" : "text-rose-300"}`}>{destination?.account_login || "<organization>"}/{nameFor(item)}</td>
                    </tr>;
                  })}
                  {!loading && visible.length === 0 && <tr><td colSpan={3} className="p-5 text-center text-slate-400">No matching repositories with successful snapshots.</td></tr>}
                </tbody>
              </table>
            </div>
            {(invalidNames || duplicateNames) && <p role="alert" className="text-xs text-rose-300">{duplicateNames ? "Two selected repositories have the same destination name. Restore them in separate batches with different prefixes." : "Destination names must be 1–100 letters, numbers, dots, underscores or hyphens, and cannot end in .git."}</p>}
            <div className="space-y-2 rounded-lg border border-amber-500/30 bg-amber-500/5 p-3 text-xs text-amber-200">
              <p>Existing destination names fail individually; repositories are never reused or overwritten. Source archive storage supplies each snapshot. Destination storage is not required.</p>
              <p>Restored GitHub Actions workflows may run. Review destination Actions settings first. Repository settings and branch protections are not recreated. A failed restore can leave a newly created or partially restored repository; inspect it before retrying.</p>
              <label className="flex items-start gap-2"><input type="checkbox" checked={confirmed} onChange={(event) => setConfirmed(event.target.checked)} />I have reviewed the destination names and understand that new private repositories will be created.</label>
            </div>
          </fieldset>

          <section className="space-y-3 border-t border-slate-800 pt-4">
            <div className="flex items-center justify-between"><h3 className="text-sm font-semibold text-white">Recent bulk restores</h3><button onClick={() => void refresh()} disabled={submitting} className={buttonSecondary} aria-label="Refresh bulk restore history"><RefreshCw className="h-3.5 w-3.5" /></button></div>
            {loading && <p className="flex items-center gap-2 text-xs text-slate-400"><LoaderCircle className="h-4 w-4 animate-spin" />Loading snapshots and history...</p>}
            {!loading && batches.length === 0 && <p className="text-xs text-slate-500">No bulk restores yet. The latest 20 batches appear here.</p>}
            {batches.map((batch) => <div key={batch.id} className="rounded-lg border border-slate-800">
              <button aria-expanded={expandedID === batch.id} onClick={() => setExpandedID(expandedID === batch.id ? "" : batch.id)} className="flex w-full flex-wrap items-center justify-between gap-2 p-3 text-left text-xs text-slate-300">
                <span>{new Date(batch.created_at).toLocaleString()} · {batch.items.length} repositories</span>
                <span>{batch.items.filter((item) => item.status === "completed").length} completed · {batch.items.filter((item) => item.status === "failed").length} failed · {batch.items.filter((item) => item.status === "pending" || item.status === "running").length} queued/running</span>
              </button>
              {expandedID === batch.id && <div className="space-y-2 border-t border-slate-800 p-3">{batch.items.map((item) => <div key={item.id} className="rounded-lg bg-slate-950/60 p-3 text-xs">
                <div className="flex flex-wrap justify-between gap-2"><span className="break-all text-slate-300">{item.source_full_name} → {item.bulk_target_full_name}</span><span className={runStatusClass(item.status)}>{item.status}</span></div>
                {item.error_message && <p className="mt-2 break-words text-rose-300">{item.error_message}</p>}
              </div>)}</div>}
            </div>)}
          </section>
        </div>
        <div className="flex items-center justify-end gap-3 border-t border-slate-800 p-4">
          <button disabled={submitting} onClick={onClose} className={buttonSecondary}>Close</button>
          <button disabled={!canSubmit} onClick={() => void submit()} className={buttonPrimary}>{submitting ? <LoaderCircle className="h-4 w-4 animate-spin" /> : <RotateCcw className="h-4 w-4" />}Queue {selected.length || ""} restores</button>
        </div>
      </div>
    </div>
  );
}
