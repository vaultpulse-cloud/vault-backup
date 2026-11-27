"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import { AlertCircle, Download, FileCheck2, LoaderCircle, RefreshCw, Search } from "lucide-react";
import { API_URL, buttonPrimary, buttonSecondary, errorMessage, githubAPI } from "./api";

type AssessmentStatus = "meets_policy" | "needs_attention" | "not_verified" | "not_applicable";
type AssessmentCounts = Record<AssessmentStatus, number>;

interface ReportRepository {
  id: string;
  full_name: string;
  backup_enabled: boolean;
  available: boolean;
  installation_id: string;
  account_login: string;
  status: string;
}

interface ReportPolicy {
  window_days: 7 | 30 | 90;
  max_backup_age_hours: number;
  minimum_retention_days: number;
  minimum_success_rate: number;
}

interface ReportSummary {
  id: string;
  created_at: string;
  workspace_name: string;
  repository_count: number;
  counts: AssessmentCounts;
}

interface AssessmentReport {
  id: string;
  version: string | number;
  workspace_name: string;
  generated_at: string;
  period_start: string;
  policy: ReportPolicy;
  disclaimer: string;
  limitations: string[];
  counts: AssessmentCounts;
  repositories: {
    id: string;
    full_name: string;
    account_login: string;
    checks: {
      id: string;
      title: string;
      status: AssessmentStatus;
      evidence: string;
      recommendation: string;
      frameworks: string[];
    }[];
  }[];
}

const defaultPolicy: ReportPolicy = {
  window_days: 30,
  max_backup_age_hours: 26,
  minimum_retention_days: 30,
  minimum_success_rate: 95,
};

const statuses: Record<AssessmentStatus, { label: string; color: string }> = {
  meets_policy: { label: "Meets policy", color: "text-emerald-400" },
  needs_attention: { label: "Needs attention", color: "text-amber-300" },
  not_verified: { label: "Not verified", color: "text-slate-300" },
  not_applicable: { label: "Not applicable", color: "text-slate-500" },
};

const statusOrder: AssessmentStatus[] = ["needs_attention", "not_verified", "meets_policy", "not_applicable"];
const statusBadge: Record<AssessmentStatus, string> = {
  needs_attention: "border-amber-500/20 bg-amber-500/10 text-amber-300",
  not_verified: "border-slate-600 bg-slate-800 text-slate-300",
  meets_policy: "border-emerald-500/20 bg-emerald-500/10 text-emerald-400",
  not_applicable: "border-slate-700 bg-slate-900 text-slate-500",
};

function repositoryCounts(repository: AssessmentReport["repositories"][number]): AssessmentCounts {
  const counts: AssessmentCounts = { needs_attention: 0, not_verified: 0, meets_policy: 0, not_applicable: 0 };
  for (const check of repository.checks) counts[check.status]++;
  return counts;
}

const numericFields = [
  { key: "max_backup_age_hours", label: "Maximum backup age (hours)", min: 1, max: 8760, step: 1 },
  { key: "minimum_retention_days", label: "Minimum retention (days)", min: 1, max: 3650, step: 1 },
  { key: "minimum_success_rate", label: "Minimum backup success rate (%)", min: 0, max: 100, step: "any" },
] as const;

const inputClass = "w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-50";

function Counts({ counts }: { counts: AssessmentCounts }) {
  return (
    <span className="flex flex-wrap gap-x-4 gap-y-1 text-xs" aria-label="Assessment check counts">
      {statusOrder.map((status) => (
        <span key={status} className={statuses[status].color}>{statuses[status].label}: {counts[status]}</span>
      ))}
    </span>
  );
}

function ResultCards({ counts }: { counts: AssessmentCounts }) {
  return (
    <div className="grid grid-cols-2 gap-3 lg:grid-cols-4" aria-label="Assessment summary">
      {statusOrder.map((status) => (
        <div key={status} className={`rounded-xl border p-4 ${statusBadge[status]}`}>
          <p className="text-3xl font-semibold tabular-nums">{counts[status]}</p>
          <p className="mt-1 text-xs font-medium">{statuses[status].label}</p>
        </div>
      ))}
    </div>
  );
}

function formatDate(value: string) {
  return new Date(value).toLocaleString();
}

function fetchReportingData(token: string, signal?: AbortSignal) {
  return Promise.allSettled([
    githubAPI<ReportRepository[] | null>(token, "/github/report-repositories", { signal }, "Could not load report repositories"),
    githubAPI<ReportSummary[] | null>(token, "/github/reports", { signal }, "Could not load report history"),
  ]);
}

export default function GitHubReporting({ token, canManage }: { token: string; canManage: boolean }) {
  const [repositories, setRepositories] = useState<ReportRepository[]>([]);
  const [selectedIDs, setSelectedIDs] = useState<string[]>([]);
  const [history, setHistory] = useState<ReportSummary[]>([]);
  const [report, setReport] = useState<AssessmentReport | null>(null);
  const [policy, setPolicy] = useState(defaultPolicy);
  const [search, setSearch] = useState("");
  const [historySearch, setHistorySearch] = useState("");
  const [historySort, setHistorySort] = useState("newest");
  const [findingSearch, setFindingSearch] = useState("");
  const [findingStatus, setFindingStatus] = useState<AssessmentStatus | "all">("all");
  const [repositorySort, setRepositorySort] = useState("priority");
  const [loading, setLoading] = useState(true);
  const [repositoriesReady, setRepositoriesReady] = useState(false);
  const [historyReady, setHistoryReady] = useState(false);
  const [repositoryError, setRepositoryError] = useState("");
  const [historyError, setHistoryError] = useState("");
  const [error, setError] = useState("");
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const actionLock = useRef(false);
  const initializedSelection = useRef(false);
  const reportSection = useRef<HTMLElement>(null);

  useEffect(() => {
    if (report?.id) reportSection.current?.scrollIntoView({ behavior: "smooth", block: "start" });
  }, [report?.id]);

  const apply = useCallback(([repositoryResult, historyResult]: Awaited<ReturnType<typeof fetchReportingData>>) => {
    if (repositoryResult.status === "fulfilled") {
      const known = repositoryResult.value ?? [];
      const preserveSelection = initializedSelection.current;
      setRepositories(known);
      setSelectedIDs((current) => preserveSelection
        ? current.filter((id) => known.some((repository) => repository.id === id))
        : known.filter((repository) => repository.backup_enabled).map((repository) => repository.id));
      initializedSelection.current = true;
      setRepositoriesReady(true);
      setRepositoryError("");
    } else {
      setRepositoryError(errorMessage(repositoryResult.reason, "Could not load report repositories"));
    }
    if (historyResult.status === "fulfilled") {
      setHistory(historyResult.value ?? []);
      setHistoryReady(true);
      setHistoryError("");
    } else {
      setHistoryError(errorMessage(historyResult.reason, "Could not load report history"));
    }
    setLoading(false);
  }, []);

  const load = useCallback(() => fetchReportingData(token).then(apply), [token, apply]);

  useEffect(() => {
    const controller = new AbortController();
    void fetchReportingData(token, controller.signal).then((results) => {
      if (!controller.signal.aborted) apply(results);
    });
    return () => controller.abort();
  }, [token, apply]);

  const runAction = async (name: string, action: () => Promise<void>) => {
    if (actionLock.current) return;
    actionLock.current = true;
    setBusyAction(name);
    setError("");
    try {
      await action();
    } catch (actionError) {
      setError(errorMessage(actionError, "Could not complete report request"));
    } finally {
      actionLock.current = false;
      setBusyAction(null);
    }
  };

  const policyValid = [7, 30, 90].includes(policy.window_days) && numericFields.every(({ key, min, max }) =>
    Number.isFinite(policy[key]) && policy[key] >= min && policy[key] <= max &&
    (key === "minimum_success_rate" || Number.isInteger(policy[key])));
  const busy = loading || busyAction !== null;
  const needle = search.trim().toLowerCase();
  const visibleRepositories = repositories.filter((repository) =>
    `${repository.full_name} ${repository.account_login}`.toLowerCase().includes(needle));
  const visibleHistory = history.filter((summary) =>
    `${summary.workspace_name} ${summary.id}`.toLowerCase().includes(historySearch.trim().toLowerCase()))
    .sort((a, b) => {
      if (historySort === "attention") {
        const difference = b.counts.needs_attention - a.counts.needs_attention || b.counts.not_verified - a.counts.not_verified;
        if (difference) return difference;
      }
      const difference = Date.parse(b.created_at) - Date.parse(a.created_at);
      return (historySort === "oldest" ? -difference : difference) || a.id.localeCompare(b.id);
    });
  const findingNeedle = findingSearch.trim().toLowerCase();
  const orderedRepositories = (report?.repositories ?? []).map((repository) => ({
    ...repository,
    counts: repositoryCounts(repository),
    checks: [...repository.checks].sort((a, b) =>
      statusOrder.indexOf(a.status) - statusOrder.indexOf(b.status) || a.title.localeCompare(b.title)),
  })).sort((a, b) =>
    (repositorySort === "priority" ? b.counts.needs_attention - a.counts.needs_attention || b.counts.not_verified - a.counts.not_verified : 0) ||
    a.full_name.toLowerCase().localeCompare(b.full_name.toLowerCase()));
  const visibleFindings = orderedRepositories.map((repository) => ({
    ...repository,
    hasRecordedChecks: repository.checks.length > 0,
    checks: repository.checks.filter((check) =>
      (findingStatus === "all" || check.status === findingStatus) &&
      `${repository.full_name} ${repository.account_login} ${check.title} ${check.evidence} ${check.recommendation} ${check.frameworks.join(" ")}`.toLowerCase().includes(findingNeedle)),
  })).filter((repository) => repository.checks.length > 0 || (!repository.hasRecordedChecks &&
    findingStatus === "all" && `${repository.full_name} ${repository.account_login}`.toLowerCase().includes(findingNeedle)));

  const showReport = (assessment: AssessmentReport) => {
    setFindingSearch("");
    setFindingStatus("all");
    setRepositorySort("priority");
    setReport(assessment);
  };

  const generate = () => {
    if (!canManage || busy || !repositoriesReady || !selectedIDs.length || selectedIDs.length > 10000 || !policyValid) return;
    void runAction("generate", async () => {
      const created = await githubAPI<{ id: string }>(token, "/github/reports", {
        method: "POST",
        body: JSON.stringify({ repository_ids: selectedIDs, policy }),
      }, "Could not generate report");
      const [assessment] = await Promise.all([
        githubAPI<AssessmentReport>(token, `/github/reports/${encodeURIComponent(created.id)}`, {}, "Report generated, but could not open it. Try opening it from history."),
        load(),
      ]);
      showReport(assessment);
    });
  };

  const openReport = (id: string) => {
    if (busy) return;
    void runAction(`open:${id}`, async () => {
      const assessment = await githubAPI<AssessmentReport>(token, `/github/reports/${encodeURIComponent(id)}`, {}, "Could not open report");
      showReport(assessment);
    });
  };

  const downloadReport = (id: string) => {
    if (busy) return;
    void runAction(`download:${id}`, async () => {
      const response = await fetch(`${API_URL}/github/reports/${encodeURIComponent(id)}/pdf`, {
        headers: { Authorization: `Bearer ${token}` },
      });
      const contentType = response.headers.get("content-type")?.toLowerCase() ?? "";
      if (!response.ok) {
        let message = "Could not download report PDF";
        if (contentType.includes("json")) {
          const data: unknown = await response.json().catch(() => null);
          if (data && typeof data === "object" && "error" in data && typeof data.error === "string") message = data.error;
        }
        throw new Error(message);
      }
      if (contentType.split(";")[0].trim() !== "application/pdf") {
        throw new Error("The server did not return a PDF report. Please try again.");
      }
      const blob = await response.blob();
      if (!blob.size) throw new Error("The server returned an empty PDF report.");
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      try {
        link.href = url;
        link.download = `backup-readiness-${id.replace(/[^a-zA-Z0-9_-]/g, "_")}.pdf`;
        document.body.appendChild(link);
        link.click();
      } finally {
        link.remove();
        // Allow the browser to start the download before releasing the blob.
        window.setTimeout(() => URL.revokeObjectURL(url), 1000);
      }
    });
  };

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold text-white">Compliance &amp; Reporting</h2>
          <p className="mt-1 text-sm text-slate-400">Immutable backup readiness assessments against your chosen policy.</p>
        </div>
        <button className={buttonSecondary} disabled={busy} onClick={() => {
          if (busy) return;
          setLoading(true);
          void runAction("refresh", () => load());
        }}>
          <RefreshCw className={`h-4 w-4 ${loading ? "animate-spin" : ""}`} /> Refresh
        </button>
      </div>

      <div className="rounded-xl border border-amber-500/20 bg-amber-500/5 p-4 text-sm text-slate-300">
        These reports assess core backup readiness, not ISO 27001 or SOC 2 certification. Framework mappings are indicative only;
        organizational controls require manual assessment. Branch protection and rulesets are not assessed, actual archive object
        inventory is not verified, and a completed restore does not prove that restored content was validated.
      </div>
      {error && <p role="alert" className="flex items-center gap-2 text-sm text-rose-400"><AlertCircle className="h-4 w-4 shrink-0" />{error}</p>}

      <section className="space-y-4 rounded-xl border border-slate-800 bg-slate-900/40 p-5">
        <h3 className="font-semibold text-white">New assessment</h3>
        {!canManage && <p className="text-sm text-slate-400">You can view and download reports. Only owners, admins, and maintainers can generate new assessments.</p>}
        <form onSubmit={(event) => { event.preventDefault(); generate(); }} className="space-y-4">
          <fieldset disabled={!canManage || busy} className="space-y-4 disabled:opacity-70">
            <legend className="sr-only">Repository selection and assessment policy</legend>
            <div className="flex flex-wrap items-center justify-between gap-3">
              <span className="text-sm text-slate-300">{selectedIDs.length} repositories selected</span>
              <label className="relative">
                <span className="sr-only">Search repositories</span>
                <Search className="pointer-events-none absolute left-3 top-2.5 h-4 w-4 text-slate-500" />
                <input type="search" value={search} onChange={(event) => setSearch(event.target.value)} placeholder="Search repositories" className={`${inputClass} pl-9`} />
              </label>
            </div>
            <p className="text-xs text-slate-400">Backup-enabled repositories are selected by default, including unavailable repositories that may need attention.</p>
            <p className="text-xs text-slate-400">Select up to 10,000 repositories per assessment.</p>
            {repositoryError && <p role="alert" className="text-sm text-rose-400">{repositoryError}</p>}
            {loading && <p role="status" className="flex items-center gap-2 text-sm text-slate-400"><LoaderCircle className="h-4 w-4 animate-spin" /> Loading repositories and report history…</p>}
            {!loading && repositoriesReady && repositories.length === 0 && <p className="text-sm text-slate-400">No known repositories. Connect GitHub and choose repositories under Repositories &amp; Backups first.</p>}
            {repositories.length > 0 && (
              <>
                <div className="flex flex-wrap gap-2">
                  <button type="button" disabled={!visibleRepositories.length} className={buttonSecondary} onClick={() => setSelectedIDs((current) => [...new Set([...current, ...visibleRepositories.map((repository) => repository.id)])])}>Select matching</button>
                  <button type="button" disabled={!visibleRepositories.length} className={buttonSecondary} onClick={() => setSelectedIDs((current) => current.filter((id) => !visibleRepositories.some((repository) => repository.id === id)))}>Deselect matching</button>
                </div>
                <div className="max-h-64 overflow-y-auto rounded-lg border border-slate-800">
                  {visibleRepositories.length === 0 && <p className="p-4 text-sm text-slate-400">No repositories match your search.</p>}
                  {visibleRepositories.map((repository) => (
                    <label key={repository.id} className="flex cursor-pointer items-start gap-3 border-b border-slate-800 p-3 last:border-0">
                      <input type="checkbox" className="mt-1 accent-indigo-500" checked={selectedIDs.includes(repository.id)} onChange={(event) => setSelectedIDs((current) => event.target.checked ? [...current, repository.id] : current.filter((id) => id !== repository.id))} />
                      <span className="min-w-0 text-sm text-slate-200">
                        <span className="block break-all">{repository.full_name}</span>
                        <span className="text-xs text-slate-500">{repository.account_login} · Backups {repository.backup_enabled ? "enabled" : "disabled"} · Installation: {repository.status}</span>
                        {!repository.available && <span className="block text-xs text-amber-300">Unavailable — included for attention, not excluded from assessment.</span>}
                      </span>
                    </label>
                  ))}
                </div>
              </>
            )}
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
              <label className="space-y-1 text-xs text-slate-400">
                <span>Assessment window</span>
                <select className={inputClass} value={policy.window_days} onChange={(event) => setPolicy((current) => ({ ...current, window_days: Number(event.target.value) as ReportPolicy["window_days"] }))}>
                  {[7, 30, 90].map((days) => <option key={days} value={days}>{days} days</option>)}
                </select>
              </label>
              {numericFields.map(({ key, label, min, max, step }) => (
                <label key={key} className="space-y-1 text-xs text-slate-400">
                  <span>{label}</span>
                  <input required type="number" min={min} max={max} step={step} className={inputClass} value={Number.isNaN(policy[key]) ? "" : policy[key]} onChange={(event) => setPolicy((current) => ({ ...current, [key]: event.target.value === "" ? NaN : Number(event.target.value) }))} />
                  <span className="block">{min}–{max}</span>
                </label>
              ))}
            </div>
          </fieldset>
          {canManage && (
            <div className="flex flex-wrap items-center gap-3">
              <button type="submit" disabled={busy || !repositoriesReady || !selectedIDs.length || selectedIDs.length > 10000 || !policyValid} className={buttonPrimary}>
                {busyAction === "generate" ? <LoaderCircle className="h-4 w-4 animate-spin" /> : <FileCheck2 className="h-4 w-4" />} Generate assessment
              </button>
              {!selectedIDs.length && <span className="text-xs text-slate-400">Select at least one repository.</span>}
              {selectedIDs.length > 10000 && <span role="alert" className="text-xs text-amber-300">Select no more than 10,000 repositories.</span>}
              {!policyValid && <span className="text-xs text-amber-300">Enter a valid policy within the displayed limits.</span>}
            </div>
          )}
        </form>
      </section>

      <section className="space-y-4 rounded-xl border border-slate-800 bg-slate-900/40 p-5">
        <div>
          <h3 className="font-semibold text-white">Report history</h3>
          <p className="mt-1 text-xs text-slate-400">Latest 50 immutable assessments. Opening or downloading a report does not recalculate it.</p>
        </div>
        {historyError && <p role="alert" className="text-sm text-rose-400">{historyError}</p>}
        {!loading && historyReady && history.length === 0 && <p className="text-sm text-slate-400">No assessments yet.</p>}
        {history.length > 0 && (
          <>
            <div className="flex flex-wrap gap-3">
              <label className="min-w-48 flex-1">
                <span className="sr-only">Search report history</span>
                <input type="search" value={historySearch} onChange={(event) => setHistorySearch(event.target.value)} placeholder="Search workspace or report ID" className={inputClass} />
              </label>
              <label>
                <span className="sr-only">Sort report history</span>
                <select value={historySort} onChange={(event) => setHistorySort(event.target.value)} className={inputClass}>
                  <option value="newest">Newest first</option>
                  <option value="oldest">Oldest first</option>
                  <option value="attention">Needs attention first</option>
                </select>
              </label>
            </div>
            <div className="overflow-x-auto rounded-lg border border-slate-800">
              <table className="w-full text-left text-sm">
                <thead className="bg-slate-950/60 text-xs text-slate-400">
                  <tr><th scope="col" className="p-3">Assessment</th><th scope="col" className="p-3">Repositories</th><th scope="col" className="p-3">Findings</th><th scope="col" className="p-3 text-right">Actions</th></tr>
                </thead>
                <tbody className="divide-y divide-slate-800">
                  {visibleHistory.map((summary) => (
                    <tr key={summary.id} className={report?.id === summary.id ? "bg-indigo-500/10" : "hover:bg-slate-800/30"}>
                      <td className="min-w-56 p-3">
                        <p className="font-medium text-slate-200">{summary.workspace_name}</p>
                        <p className="mt-1 text-xs text-slate-400">{formatDate(summary.created_at)}</p>
                        <p className="mt-1 font-mono text-[10px] text-slate-500">{summary.id}</p>
                      </td>
                      <td className="p-3 tabular-nums text-slate-300">{summary.repository_count}</td>
                      <td className="min-w-64 p-3"><Counts counts={summary.counts} /></td>
                      <td className="p-3">
                        <div className="flex justify-end gap-2">
                          <button disabled={busy} className={buttonSecondary} onClick={() => openReport(summary.id)}>{busyAction === `open:${summary.id}` ? "Opening…" : "Open"}</button>
                          <button disabled={busy} className={buttonSecondary} onClick={() => downloadReport(summary.id)} aria-label={`Download PDF for ${summary.workspace_name}, ${formatDate(summary.created_at)}`}><Download className="h-4 w-4" />{busyAction === `download:${summary.id}` ? "Downloading…" : "PDF"}</button>
                        </div>
                      </td>
                    </tr>
                  ))}
                  {visibleHistory.length === 0 && <tr><td colSpan={4} className="p-4 text-slate-400">No reports match your search.</td></tr>}
                </tbody>
              </table>
            </div>
          </>
        )}
      </section>

      {report && (
        <section ref={reportSection} className="scroll-mt-24 space-y-5 rounded-xl border border-indigo-500/30 bg-slate-900/40 p-5" aria-label="Opened assessment">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="min-w-0">
              <h3 className="break-words font-semibold text-white">{report.workspace_name} — backup readiness</h3>
              <p className="mt-1 break-all text-xs text-slate-400">Report {report.id} · Version {report.version} · Generated {formatDate(report.generated_at)}</p>
              <p className="mt-1 text-xs text-slate-400">Period: {formatDate(report.period_start)} – {formatDate(report.generated_at)}</p>
            </div>
            <div className="flex gap-2">
              <button disabled={busy} className={buttonSecondary} onClick={() => downloadReport(report.id)}><Download className="h-4 w-4" /> Download PDF</button>
              <button disabled={busy} className={buttonSecondary} onClick={() => setReport(null)}>Close</button>
            </div>
          </div>
          <ResultCards counts={report.counts} />
          <p className="text-xs text-slate-500">Counts describe checks, not a compliance score. Filters below affect this view only; the PDF always includes the full saved assessment.</p>
          <div className="grid grid-cols-2 gap-3 rounded-lg border border-slate-800 bg-slate-950/40 p-4 text-sm lg:grid-cols-4">
            <div><p className="text-xs text-slate-500">Evidence window</p><p className="mt-1 text-slate-200">{report.policy.window_days} days</p></div>
            <div><p className="text-xs text-slate-500">Maximum backup age</p><p className="mt-1 text-slate-200">{report.policy.max_backup_age_hours} hours</p></div>
            <div><p className="text-xs text-slate-500">Minimum retention</p><p className="mt-1 text-slate-200">{report.policy.minimum_retention_days} days</p></div>
            <div><p className="text-xs text-slate-500">Minimum success rate</p><p className="mt-1 text-slate-200">{report.policy.minimum_success_rate}%</p></div>
          </div>
          <p className="whitespace-pre-wrap text-sm text-slate-400">{report.disclaimer}</p>
          {report.limitations?.length > 0 && (
            <details className="rounded-lg border border-slate-800 p-4 text-sm text-slate-400">
              <summary className="cursor-pointer font-semibold text-slate-200">Scope and limitations ({report.limitations.length})</summary>
              <ul className="mt-3 list-disc space-y-1 pl-5">{report.limitations.map((limitation, index) => <li key={index}>{limitation}</li>)}</ul>
            </details>
          )}
          <div className="space-y-3 border-t border-slate-800 pt-5">
            <h4 className="font-semibold text-white">Repository findings</h4>
            <div className="grid gap-3 sm:grid-cols-3">
              <label><span className="sr-only">Search report findings</span><input type="search" className={inputClass} value={findingSearch} onChange={(event) => setFindingSearch(event.target.value)} placeholder="Search repositories or findings" /></label>
              <label><span className="sr-only">Filter finding status</span><select className={inputClass} value={findingStatus} onChange={(event) => setFindingStatus(event.target.value as AssessmentStatus | "all")}><option value="all">All statuses</option>{statusOrder.map((status) => <option key={status} value={status}>{statuses[status].label}</option>)}</select></label>
              <label><span className="sr-only">Sort report repositories</span><select className={inputClass} value={repositorySort} onChange={(event) => setRepositorySort(event.target.value)}><option value="priority">Needs attention first</option><option value="name">Repository name A–Z</option></select></label>
            </div>
            <p className="text-xs text-slate-400" role="status">{visibleFindings.length} of {report.repositories.length} repositories shown. Findings are ordered by attention, evidence gaps, then passing checks.</p>
          </div>
          {visibleFindings.length === 0 && <p className="text-sm text-slate-400">No findings match these filters.</p>}
          {visibleFindings.map((repository) => (
            <details key={`${report.id}:${repository.id}`} open={repository.counts.needs_attention > 0 || findingStatus !== "all" || findingNeedle !== ""} className="group rounded-xl border border-slate-800 bg-slate-950/30 p-4">
              <summary className="cursor-pointer text-slate-200">
                <span className="break-all font-semibold">{repository.full_name}</span>
                <span className="ml-2 text-xs text-slate-500">({repository.account_login})</span>
                <span className="mt-2 block"><Counts counts={repository.counts} /></span>
              </summary>
              <div className="mt-4 space-y-3">
              {repository.checks.length === 0 && <p className="text-sm text-slate-400">No checks recorded for this repository.</p>}
              {repository.checks.map((check) => (
                <div key={check.id} className="space-y-3 rounded-lg border border-slate-800 bg-slate-900/50 p-4 text-sm">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h5 className="font-medium text-slate-200">{check.title}</h5>
                    <span className={`rounded-full border px-2.5 py-1 text-xs font-medium ${statusBadge[check.status]}`}>{statuses[check.status].label}</span>
                  </div>
                  <p className="whitespace-pre-wrap break-words text-slate-400"><span className="text-slate-300">Evidence: </span>{check.evidence || "No evidence recorded."}</p>
                  {check.recommendation && <p className="whitespace-pre-wrap break-words text-slate-400"><span className="text-slate-300">Recommendation: </span>{check.recommendation}</p>}
                  {check.frameworks?.length > 0 && <p className="text-xs text-slate-500">Indicative framework mappings: {check.frameworks.join(" · ")}</p>}
                </div>
              ))}
              </div>
            </details>
          ))}
        </section>
      )}
    </div>
  );
}
