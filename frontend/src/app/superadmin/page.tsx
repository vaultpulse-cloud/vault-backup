"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import { ArrowLeft, GitBranch, RefreshCw, ShieldCheck } from "lucide-react";
import Logo from "@/components/Logo";
import { API_URL } from "@/components/github/api";

interface GitHubMetrics {
  github_installations: number;
  repositories: number;
  selected_repositories: number;
  snapshots: number;
  failed_backups: number;
  restores: number;
  storage_targets: number;
}

interface Organization extends GitHubMetrics {
  id: string;
  name: string;
  active_members: number;
  pending_invites: number;
  owner_email: string;
}

interface User {
  id: string;
  name: string;
  email: string;
  mfa_enabled: boolean;
  is_google_user: boolean;
  is_github_user: boolean;
  is_super_admin: boolean;
  is_blocked: boolean;
  created_at: string;
  memberships: {
    org_id: string;
    org_name: string;
    role: string;
    status: string;
    }[];
}

interface Overview {
  totals: GitHubMetrics & { organizations: number; users: number; blocked_users: number };
  organizations: Organization[];
  recent_users: User[];
}

const control = "rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-slate-200 focus:outline-none focus:ring-2 focus:ring-indigo-400 disabled:opacity-50";
const button = "rounded-lg border border-slate-700 bg-slate-800 px-3 py-2 text-xs font-medium hover:bg-slate-700 disabled:cursor-not-allowed disabled:opacity-50";
const cell = "px-4 py-4 align-top";
const metrics: [keyof Overview["totals"], string][] = [
  ["organizations", "Organizations"],
  ["users", "Users"],
  ["github_installations", "Active GitHub installations"],
  ["repositories", "Available repositories"],
  ["selected_repositories", "Selected repositories"],
  ["snapshots", "Completed snapshot records"],
  ["failed_backups", "Failed backups (all time)"],
  ["restores", "Restores"],
  ["storage_targets", "Storage targets"],
  ["blocked_users", "Blocked users"],
];

async function request<T>(token: string, path: string, options?: RequestInit): Promise<T> {
  const response = await fetch(`${API_URL}${path}`, {
    ...options,
    headers: {
      Authorization: `Bearer ${token}`,
      ...(options?.body ? { "Content-Type": "application/json" } : {}),
    },
    cache: "no-store",
  });
  const data = await response.json().catch(() => null);
  if (!response.ok) {
    const detail = typeof data?.error === "string" ? data.error : typeof data?.message === "string" ? data.message : response.statusText;
    const guidance = response.status === 401 ? "Your session has expired. Sign in again." :
      response.status === 403 ? "Super admin access is required." : "Please retry.";
    throw new Error(`${detail || "Request failed"} (HTTP ${response.status}). ${guidance}`);
  }
  return data as T;
}

type Mutation = (path: string, body: object, confirmation: string) => Promise<void>;

export default function SuperAdminPage() {
  const router = useRouter();
  const [token, setToken] = useState("");
  const [overview, setOverview] = useState<Overview | null>(null);
  const [currentUserId, setCurrentUserId] = useState<string | null>(null);
  const [identityError, setIdentityError] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [success, setSuccess] = useState("");
  const locked = useRef(false);
  const [orgSearch, setOrgSearch] = useState("");
  const [userSearch, setUserSearch] = useState("");
  const [userAccess, setUserAccess] = useState("all");
  const [userRole, setUserRole] = useState("all");
  const [userProvider, setUserProvider] = useState("all");

  const load = useCallback(async (activeToken: string) => {
    setLoading(true);
    setError("");
    await Promise.all([
      request<Overview>(activeToken, "/superadmin/overview")
        .then(setOverview)
        .catch((err: unknown) => setError(err instanceof Error ? err.message : "Unable to load the GitHub console.")),
      request<{ user: { id: string } }>(activeToken, "/user/me")
        .then(({ user }) => {
          if (!user?.id) throw new Error("The identity response did not include a user ID.");
          setCurrentUserId(user.id);
          setIdentityError("");
        })
        .catch((err: unknown) => {
          setCurrentUserId(null);
          setIdentityError(`User actions are disabled because your identity could not be verified. ${err instanceof Error ? err.message : "Refresh to retry."}`);
        }),
    ]);
    setLoading(false);
  }, []);

  useEffect(() => {
    let active = true;
    void Promise.resolve().then(() => {
      if (!active) return;
      const stored = localStorage.getItem("vaultpulse_token");
      if (!stored) {
        router.replace("/");
        return;
      }
      setToken(stored);
      void load(stored);
    });
    return () => { active = false; };
  }, [load, router]);

  async function refresh() {
    if (locked.current || loading || !token) return;
    locked.current = true;
    setSuccess("");
    try {
      await load(token);
    } finally {
      locked.current = false;
    }
  }

  const mutate: Mutation = async (path, body, confirmation) => {
    if (locked.current || loading || !token) return;
    locked.current = true;
    if (!window.confirm(confirmation)) {
      locked.current = false;
      return;
    }
    setBusy(true);
    setError("");
    setSuccess("");
    let applied = false;
    try {
      await request<unknown>(token, path, { method: "PATCH", body: JSON.stringify(body) });
      applied = true;
      const data = await request<Overview>(token, "/superadmin/overview");
      setOverview(data);
      setSuccess("Change saved. The console has been refreshed.");
    } catch (err) {
      setError(`${applied ? "Change saved, but refreshing the console failed. Displayed data may be stale; refresh before making another change." : "Change was not saved. The console and your selections have been retained."} ${err instanceof Error ? err.message : "An unexpected request error occurred."}`);
    } finally {
      setBusy(false);
      locked.current = false;
    }
  };

  const disabled = loading || busy;
  const organizations = (overview?.organizations ?? []).filter((org) => `${org.name} ${org.id} ${org.owner_email}`.toLowerCase().includes(orgSearch.trim().toLowerCase()));
  const users = (overview?.recent_users ?? []).filter((user) => {
    const memberships = (user.memberships ?? []).map((membership) => `${membership.org_name} ${membership.org_id} ${membership.role} ${membership.status}`).join(" ");
    return `${user.name} ${user.email} ${user.id} ${memberships}`.toLowerCase().includes(userSearch.trim().toLowerCase()) &&
      (userAccess === "all" || user.is_blocked === (userAccess === "blocked")) &&
      (userRole === "all" || user.is_super_admin === (userRole === "admin")) &&
      (userProvider === "all" || (userProvider === "github" ? user.is_github_user : userProvider === "google" ? user.is_google_user : !user.is_github_user && !user.is_google_user));
  });

  return (
    <div className="min-h-screen bg-slate-950 font-sans text-slate-100">
      <header className="border-b border-slate-800 bg-slate-900/60">
        <div className="mx-auto flex min-h-16 max-w-screen-2xl flex-wrap items-center justify-between gap-3 px-6 py-3">
          <div className="flex items-center gap-3">
            <Link href="/dashboard" aria-label="Back to dashboard" className={button}><ArrowLeft className="h-4 w-4" /></Link>
            <Logo variant="full" height={30} className="h-7 w-auto" />
            <span className="rounded-md bg-amber-500/10 px-2 py-1 text-xs text-amber-300">Super admin</span>
          </div>
          <button className={`${button} flex items-center gap-2`} disabled={disabled || !token} onClick={() => void refresh()}>
            <RefreshCw className={`h-4 w-4 ${disabled ? "animate-spin" : ""}`} /> {busy ? "Saving…" : loading ? "Loading…" : "Refresh"}
          </button>
        </div>
      </header>

      <main className="mx-auto max-w-screen-2xl space-y-6 p-6">
        <div>
          <h1 className="flex items-center gap-2 text-2xl font-bold"><GitBranch className="h-6 w-6" /> GitHub platform console</h1>
          <p className="mt-2 text-sm text-slate-400">Platform-wide GitHub protection and user access.</p>
        </div>
        {error && <div role="alert" className="rounded-xl border border-rose-500/30 bg-rose-500/10 p-4 text-sm text-rose-200">{error}</div>}
        {identityError && <div role="alert" className="rounded-xl border border-amber-500/30 p-4 text-sm text-amber-200">{identityError}</div>}
        {success && <div role="status" className="rounded-xl border border-emerald-500/30 p-4 text-sm text-emerald-200">{success}</div>}
        {loading && !overview && <p role="status" className="py-12 text-center text-slate-400">Loading GitHub platform overview…</p>}
        {!loading && !overview && <div className="py-10 text-center text-sm text-slate-400">The console could not be loaded. Refresh to retry or <Link className="text-indigo-300 underline" href="/dashboard">return to your dashboard</Link>.</div>}

        {overview && <>
          <div className="grid grid-cols-2 gap-3 md:grid-cols-5">
            {metrics.map(([key, label]) => <div key={key} className="rounded-xl border border-slate-800 bg-slate-900/60 p-4">
              <p className="text-xs text-slate-400">{label}</p>
              <p className={`mt-2 text-2xl font-bold ${key === "failed_backups" || key === "blocked_users" ? "text-rose-300" : ""}`}>{overview.totals[key].toLocaleString()}</p>
            </div>)}
          </div>
          <p className="text-xs text-slate-400">Installations and repositories count active / available connections. Snapshot counts represent completed backup records with an archive key, not verified storage inventory. Failed backups count all failed runs, not a recent time window.</p>

          <section className="overflow-hidden rounded-xl border border-slate-800 bg-slate-900/40" aria-labelledby="organizations-heading">
            <div className="space-y-3 p-4">
              <h2 id="organizations-heading" className="font-semibold">Organizations <span className="text-sm font-normal text-slate-400">({organizations.length} of {overview.organizations.length})</span></h2>
              <div className="flex flex-wrap gap-2">
                <input aria-label="Search organizations" placeholder="Search workspace or owner…" className={`${control} min-w-64 flex-1`} value={orgSearch} onChange={(event) => setOrgSearch(event.target.value)} />
              </div>
            </div>
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead className="bg-slate-800/50 text-xs text-slate-400"><tr>
                  {["Workspace / owner", "Members", "GitHub protection", "Backups / storage"].map((label) => <th key={label} scope="col" className="px-4 py-3">{label}</th>)}
                </tr></thead>
                <tbody className="divide-y divide-slate-800">
                  {organizations.map((org) => <tr key={org.id}>
                    <td className={cell}><p className="font-medium">{org.name}</p><p className="mt-1 text-xs text-slate-400">{org.owner_email || "No owner email"}</p><p className="mt-1 break-all text-xs text-slate-500">{org.id}</p></td>
                    <td className={`${cell} whitespace-nowrap`}><p>{org.active_members} active</p><p className="mt-1 text-xs text-slate-400">{org.pending_invites} pending invites</p></td>
                    <td className={`${cell} whitespace-nowrap`}><p>{org.github_installations} active installations</p><p className="mt-1 text-xs text-slate-400">{org.selected_repositories} selected / {org.repositories} available repositories</p></td>
                    <td className={`${cell} whitespace-nowrap`}><p>{org.snapshots} completed snapshot records</p><p className={org.failed_backups ? "mt-1 text-xs text-rose-300" : "mt-1 text-xs text-slate-400"}>{org.failed_backups} failed backups (all time)</p><p className="mt-1 text-xs text-slate-400">{org.restores} restores · {org.storage_targets} storage targets</p></td>
                  </tr>)}
                  {!organizations.length && <tr><td colSpan={4} className="p-8 text-center text-slate-400">{overview.organizations.length ? "No organizations match your search and filters." : "No organizations yet. Workspaces will appear here when created."}</td></tr>}
                </tbody>
              </table>
            </div>
          </section>

          <section className="overflow-hidden rounded-xl border border-slate-800 bg-slate-900/40" aria-labelledby="users-heading">
            <div className="space-y-3 p-4">
              <h2 id="users-heading" className="flex items-center gap-2 font-semibold"><ShieldCheck className="h-4 w-4" /> All users <span className="text-sm font-normal text-slate-400">({users.length} of {overview.recent_users.length})</span></h2>
              <p className="text-xs text-slate-400">Includes users without memberships. Your own access and super admin role cannot be changed here.</p>
              <div className="flex flex-wrap gap-2">
                <input aria-label="Search users" placeholder="Search name, email, workspace, membership…" className={`${control} min-w-64 flex-1`} value={userSearch} onChange={(event) => setUserSearch(event.target.value)} />
                <select aria-label="Filter user access" className={control} value={userAccess} onChange={(event) => setUserAccess(event.target.value)}><option value="all">All user access</option><option value="active">Active users</option><option value="blocked">Blocked users</option></select>
                <select aria-label="Filter platform role" className={control} value={userRole} onChange={(event) => setUserRole(event.target.value)}><option value="all">All platform roles</option><option value="admin">Super admins</option><option value="standard">Standard users</option></select>
                <select aria-label="Filter sign-in provider" className={control} value={userProvider} onChange={(event) => setUserProvider(event.target.value)}><option value="all">All sign-in providers</option><option value="github">GitHub</option><option value="google">Google</option><option value="email">Email only</option></select>
              </div>
            </div>
            <div className="overflow-x-auto">
              <table className="w-full text-left text-sm">
                <thead className="bg-slate-800/50 text-xs text-slate-400"><tr>{["User", "Authentication", "Workspace memberships", "Platform role / access", "Created", "Actions"].map((label) => <th key={label} scope="col" className="px-4 py-3">{label}</th>)}</tr></thead>
                <tbody className="divide-y divide-slate-800">
                  {users.map((user) => {
                    const self = currentUserId === user.id;
                    const userDisabled = disabled || !currentUserId || self;
                    return <tr key={user.id}>
                      <td className={cell}><p className="font-medium">{user.name || "Unnamed user"} {self && <span className="text-xs text-indigo-300">(you)</span>}</p><p className="mt-1 text-xs text-slate-400">{user.email}</p></td>
                      <td className={cell}><p>{[user.is_github_user && "GitHub", user.is_google_user && "Google"].filter(Boolean).join(" + ") || "Email"}</p><p className="mt-1 text-xs text-slate-400">MFA {user.mfa_enabled ? "enabled" : "not enabled"}</p></td>
                      <td className={cell}>{user.memberships?.length ? <ul className="space-y-2">{user.memberships.map((membership, index) => <li key={`${membership.org_id}:${index}`}><p>{membership.org_name}</p><p className="text-xs text-slate-400">{membership.role} · {membership.status}</p></li>)}</ul> : <span className="text-slate-500">No workspace memberships</span>}</td>
                      <td className={cell}><p>{user.is_super_admin ? "Super admin" : "Standard user"}</p><p className={`mt-1 text-xs ${user.is_blocked ? "text-rose-300" : "text-emerald-300"}`}>{user.is_blocked ? "Blocked" : "Active"}</p></td>
                      <td className={`${cell} whitespace-nowrap`}>{user.created_at && !Number.isNaN(Date.parse(user.created_at)) ? new Date(user.created_at).toLocaleDateString() : "Unknown"}</td>
                      <td className={cell}><div className="flex min-w-40 flex-col gap-2">
                        <button className={button} disabled={userDisabled} title={self ? "You cannot change your own role" : !currentUserId ? "Identity verification required" : undefined} onClick={() => void mutate(`/superadmin/users/${encodeURIComponent(user.id)}/super-admin`, { is_super_admin: !user.is_super_admin }, `${user.is_super_admin ? "Remove super admin privileges from" : "Grant super admin privileges to"} ${user.email}?\n\n${user.is_super_admin ? "They will lose access to this platform console." : "They will be able to manage every workspace and user, including user access."}`)}>{user.is_super_admin ? "Remove super admin" : "Grant super admin"}</button>
                        <button className={`${button} ${user.is_blocked ? "text-emerald-300" : "text-rose-300"}`} disabled={userDisabled} title={self ? "You cannot block yourself" : !currentUserId ? "Identity verification required" : undefined} onClick={() => void mutate(`/superadmin/users/${encodeURIComponent(user.id)}/access`, { is_blocked: !user.is_blocked }, `${user.is_blocked ? "Unblock" : "Block"} ${user.email}?\n\n${user.is_blocked ? "This restores the user's platform access." : "This denies the user's platform access. Their existing backups remain in storage."}`)}>{user.is_blocked ? "Unblock user" : "Block user"}</button>
                      </div></td>
                    </tr>;
                  })}
                  {!users.length && <tr><td colSpan={6} className="p-8 text-center text-slate-400">{overview.recent_users.length ? "No users match your search and filters." : "No users to display."}</td></tr>}
                </tbody>
              </table>
            </div>
          </section>
        </>}
      </main>
    </div>
  );
}
