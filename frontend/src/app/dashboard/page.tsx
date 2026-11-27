"use client";

import React, { useState, useEffect, useRef } from "react";
import Link from "next/link";
import { useRouter } from "next/navigation";
import {
  Layers,
  CheckCircle2,
  AlertCircle,
  Plus,
  LogOut,
  User as UserIcon,
  Settings,
  Lock,
  Trash2,
  UserPlus,
  KeyRound,
  Building2,
  Clock,
  Send,
  ArrowLeft,
  ShieldCheck,
  ChevronDown,
  GitBranch,
  FileCheck2,
} from "lucide-react";
import Logo from "@/components/Logo";
import GitHubConnections from "@/components/github/GitHubConnections";
import GitHubOverview from "@/components/github/GitHubOverview";
import GitHubRepositories from "@/components/github/GitHubRepositories";
import GitHubReporting from "@/components/github/GitHubReporting";

interface User {
  id: string;
  email: string;
  name: string;
  avatar_url?: string;
  google_id?: string;
  github_id?: string;
  has_password?: boolean;
  mfa_enabled: boolean;
  is_super_admin?: boolean;
}

interface OrgMember {
  id: string;
  org_id: string;
  user_id: string;
  role: "owner" | "admin" | "maintainer" | "viewer";
  status: "active" | "pending";
  invited_at?: string;
  joined_at?: string;
  user?: {
    id: string;
    email: string;
    name: string;
    mfa_enabled?: boolean;
    google_id?: string;
  };
}

interface Organization {
  id: string;
  name: string;
  description?: string;
  website?: string;
  created_at?: string;
  members?: OrgMember[];
}

type DashboardTab = "overview" | "repositories" | "compliance" | "org" | "settings";
const dashboardTabs: DashboardTab[] = ["overview", "repositories", "compliance", "org", "settings"];

export default function Dashboard() {
  const router = useRouter();
  const [activeTab, setActiveTab] = useState<DashboardTab>("overview");
  // Result of the GitHub App install callback (?github_install=success|error).
  const [githubInstallResult, setGithubInstallResult] = useState<string | null>(null);
  const [isUserMenuOpen, setIsUserMenuOpen] = useState(false);
  const userMenuRef = useRef<HTMLDivElement>(null);
  const [user, setUser] = useState<User | null>(null);
  const [org, setOrg] = useState<Organization | null>(null);
  const [token, setToken] = useState<string>("");
  const [authChecking, setAuthChecking] = useState<boolean>(true);

  // MFA Settings Modal
  const [isMfaModalOpen, setIsMfaModalOpen] = useState(false);
  const [mfaSetupData, setMfaSetupData] = useState<{ secret: string; qr_code_url: string } | null>(null);
  const [mfaVerifyCode, setMfaVerifyCode] = useState("");
  const [mfaMsg, setMfaMsg] = useState<{ type: "success" | "error"; text: string } | null>(null);

  // User Settings: Profile & Password
  const [profileName, setProfileName] = useState("");
  const [isEditingProfile, setIsEditingProfile] = useState(false);
  const [profileSaving, setProfileSaving] = useState(false);
  const [profileMsg, setProfileMsg] = useState<{ type: "success" | "error"; text: string } | null>(null);
  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmNewPassword, setConfirmNewPassword] = useState("");
  const [passwordSaving, setPasswordSaving] = useState(false);
  const [passwordMsg, setPasswordMsg] = useState<{ type: "success" | "error"; text: string } | null>(null);

  // Org Member Invite State
  const [newOrgName, setNewOrgName] = useState("");
  const [inviteEmail, setInviteEmail] = useState("");
  const [inviteRole, setInviteRole] = useState<"admin" | "maintainer" | "viewer">("viewer");
  const [yourRole, setYourRole] = useState<string>("");
  const [orgError, setOrgError] = useState<string | null>(null);
  const [orgSuccess, setOrgSuccess] = useState<string | null>(null);

  // Org Settings Edit State
  const [isEditingOrg, setIsEditingOrg] = useState(false);
  const [editOrgName, setEditOrgName] = useState("");
  const [editOrgDescription, setEditOrgDescription] = useState("");
  const [editOrgWebsite, setEditOrgWebsite] = useState("");
  const [transferTargetId, setTransferTargetId] = useState("");

  const API_URL = process.env.NEXT_PUBLIC_API_URL || "/api/v1";
  const [githubLinkBusy, setGithubLinkBusy] = useState(false);
  const [githubLinkError, setGithubLinkError] = useState("");

  // Check authentication on mount
  useEffect(() => {
    if (typeof window !== "undefined") {
      const urlParams = new URLSearchParams(window.location.search);
      const urlToken = urlParams.get("token");
      if (urlParams.get("github_mfa") === "1") {
        router.push("/?github_mfa=1");
        return;
      }
      let activeToken = "";
      if (urlToken) {
        localStorage.setItem("vaultpulse_token", urlToken);
        activeToken = urlToken;
        window.history.replaceState({}, document.title, window.location.pathname);
      } else {
        activeToken = localStorage.getItem("vaultpulse_token") || "";
      }

      if (!activeToken) {
        // Not logged in -> redirect to public landing page
        router.push("/");
        return;
      }

      // Browser storage is only available after hydration.
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setToken(activeToken);
    }
  }, [router]);

  const authHeaders = {
    "Content-Type": "application/json",
    ...(token ? { Authorization: `Bearer ${token}` } : {}),
  };

  const fetchUserData = async () => {
    if (!token) return;
    try {
      const res = await fetch(`${API_URL}/user/me`, { headers: authHeaders });
      if (res.ok) {
        const data = await res.json();
        setUser(data.user);
      } else if (res.status === 401) {
        // Token invalid -> clear and redirect
        localStorage.removeItem("vaultpulse_token");
        router.push("/");
      }
    } catch (err) {
      console.error("Failed to fetch user", err);
    } finally {
      setAuthChecking(false);
    }
  };

  const fetchOrgDetails = async () => {
    if (!token) return;
    try {
      const res = await fetch(`${API_URL}/organization`, { headers: authHeaders });
      if (res.ok) {
        const data = await res.json();
        setOrg(data.organization || data);
        if (data.your_role) setYourRole(data.your_role);
      } else if (res.status === 404) {
        setOrg(null);
        // Brand-new users (no org yet, e.g. first Google sign-in) would
        // otherwise land on an empty "Overview" tab with no visible way to
        // create one - the "Organization Settings" menu link only appears
        // for existing owners/admins. Send them straight to the tab that
        // has the Create Organization form.
        setActiveTab((current) => (current === "overview" || sessionStorage.getItem("vaultpulse_checkout") ? "org" : current));
      }
    } catch (err) {
      console.error("Failed to load org", err);
    }
  };

  useEffect(() => {
    if (token) {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      fetchUserData();
      fetchOrgDetails();
    }
  }, [token]);

  // Deep-link into a specific tab, e.g. /dashboard?tab=org.
  useEffect(() => {
    if (typeof window === "undefined") return;
    const params = new URLSearchParams(window.location.search);
    const tab = params.get("tab");
    if (tab && (dashboardTabs as string[]).includes(tab)) {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      setActiveTab(tab as DashboardTab);
    }
    // The GitHub App install callback lands here; show the result next to the connections.
    const installResult = params.get("github_install");
    if (installResult) {
      setGithubInstallResult(installResult);
      setActiveTab("org");
      window.history.replaceState({}, "", window.location.pathname);
    }
  }, []);

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      if (userMenuRef.current && !userMenuRef.current.contains(e.target as Node)) {
        setIsUserMenuOpen(false);
      }
    };
    document.addEventListener("mousedown", handleClickOutside);
    return () => document.removeEventListener("mousedown", handleClickOutside);
  }, []);

  const handleLogout = () => {
    localStorage.removeItem("vaultpulse_token");
    setToken("");
    setUser(null);
    router.push("/");
  };

  // MFA Setup Handlers
  const handleStartMfaSetup = async () => {
    setMfaMsg(null);
    try {
      const res = await fetch(`${API_URL}/mfa/setup`, { headers: authHeaders });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to generate MFA setup");
      setMfaSetupData(data);
      setIsMfaModalOpen(true);
    } catch (err: unknown) {
      alert(err instanceof Error ? err.message : "Error initializing MFA");
    }
  };

  const handleVerifyAndEnableMfa = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!mfaSetupData) return;
    try {
      const res = await fetch(`${API_URL}/mfa/enable`, {
        method: "POST",
        headers: authHeaders,
        body: JSON.stringify({
          secret: mfaSetupData.secret,
          code: mfaVerifyCode,
        }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to enable MFA");
      setMfaMsg({ type: "success", text: "Two-Factor Authentication is now active!" });
      setTimeout(() => {
        setIsMfaModalOpen(false);
        setMfaSetupData(null);
        setMfaVerifyCode("");
        fetchUserData();
      }, 1500);
    } catch (err: unknown) {
      setMfaMsg({ type: "error", text: err instanceof Error ? err.message : "MFA verification failed" });
    }
  };

  const handleDisableMfa = async () => {
    if (!confirm("Are you sure you want to disable Two-Factor Authentication?")) return;
    try {
      const res = await fetch(`${API_URL}/mfa/disable`, {
        method: "POST",
        headers: authHeaders,
      });
      if (res.ok) {
        alert("MFA disabled successfully");
        fetchUserData();
      }
    } catch (err) {
      console.error(err);
    }
  };

  const handleStartEditProfile = () => {
    setProfileName(user?.name || "");
    setProfileMsg(null);
    setIsEditingProfile(true);
  };

  const handleSaveProfile = async (e: React.FormEvent) => {
    e.preventDefault();
    setProfileSaving(true);
    setProfileMsg(null);
    try {
      const res = await fetch(`${API_URL}/user/profile`, {
        method: "PUT",
        headers: authHeaders,
        body: JSON.stringify({ name: profileName }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to update profile");
      setProfileMsg({ type: "success", text: "Profile updated successfully." });
      setIsEditingProfile(false);
      await fetchUserData();
    } catch (err: unknown) {
      setProfileMsg({ type: "error", text: err instanceof Error ? err.message : "Failed to update profile" });
    } finally {
      setProfileSaving(false);
    }
  };

  const handleChangePassword = async (e: React.FormEvent) => {
    e.preventDefault();
    setPasswordMsg(null);
    if (newPassword.length < 6) {
      setPasswordMsg({ type: "error", text: "New password must be at least 6 characters." });
      return;
    }
    if (newPassword !== confirmNewPassword) {
      setPasswordMsg({ type: "error", text: "New password and confirmation do not match." });
      return;
    }
    setPasswordSaving(true);
    try {
      const res = await fetch(`${API_URL}/user/change-password`, {
        method: "POST",
        headers: authHeaders,
        body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to change password");
      setPasswordMsg({ type: "success", text: "Password changed successfully." });
      setCurrentPassword("");
      setNewPassword("");
      setConfirmNewPassword("");
    } catch (err: unknown) {
      setPasswordMsg({ type: "error", text: err instanceof Error ? err.message : "Failed to change password" });
    } finally {
      setPasswordSaving(false);
    }
  };

  // Organization and member management
  const handleCreateOrg = async (e: React.FormEvent) => {
    e.preventDefault();
    setOrgError(null);
    setOrgSuccess(null);
    try {
      const res = await fetch(`${API_URL}/organization`, {
        method: "POST",
        headers: authHeaders,
        body: JSON.stringify({ name: newOrgName }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to create organization");
      setNewOrgName("");
      setOrgSuccess("Organization created successfully!");
      await fetchOrgDetails();
      await fetchUserData();
    } catch (err: unknown) {
      setOrgError(err instanceof Error ? err.message : "Failed to create organization");
    }
  };

  const handleInviteMember = async (e: React.FormEvent) => {
    e.preventDefault();
    setOrgError(null);
    setOrgSuccess(null);

    try {
      const res = await fetch(`${API_URL}/organization/members`, {
        method: "POST",
        headers: authHeaders,
        body: JSON.stringify({
          email: inviteEmail,
          role: inviteRole,
        }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to add user");
      setOrgSuccess(`Invitation email submitted for ${inviteEmail} as ${inviteRole.toUpperCase()}. They can sign up or sign in to join.`);
      setInviteEmail("");
      await fetchOrgDetails();
    } catch (err: unknown) {
      setOrgError(err instanceof Error ? err.message : "Failed to invite member");
      await fetchOrgDetails();
    }
  };

  const handleResendInvite = async (memberId: string) => {
    setOrgError(null);
    setOrgSuccess(null);
    try {
      const res = await fetch(`${API_URL}/organization/members/${memberId}/resend`, {
        method: "POST",
        headers: authHeaders,
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to resend invitation");
      setOrgSuccess(data.message || "Invitation email resent successfully.");
      await fetchOrgDetails();
    } catch (err: unknown) {
      setOrgError(err instanceof Error ? err.message : "Failed to resend invitation");
    }
  };

  const handleRemoveMember = async (memberId: string) => {
    if (!confirm("Remove this member from the organization?")) return;
    try {
      const res = await fetch(`${API_URL}/organization/members/${memberId}`, {
        method: "DELETE",
        headers: authHeaders,
      });
      if (res.ok) {
        await fetchOrgDetails();
      }
    } catch (err) {
      console.error(err);
    }
  };

  const handleStartEditOrg = () => {
    setEditOrgName(org?.name || "");
    setEditOrgDescription(org?.description || "");
    setEditOrgWebsite(org?.website || "");
    setOrgError(null);
    setOrgSuccess(null);
    setIsEditingOrg(true);
  };

  const handleSaveOrgSettings = async (e: React.FormEvent) => {
    e.preventDefault();
    setOrgError(null);
    setOrgSuccess(null);
    try {
      const res = await fetch(`${API_URL}/organization`, {
        method: "PUT",
        headers: authHeaders,
        body: JSON.stringify({
          name: editOrgName,
          description: editOrgDescription,
          website: editOrgWebsite,
        }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to update organization");
      setOrgSuccess("Organization settings updated successfully!");
      setIsEditingOrg(false);
      await fetchOrgDetails();
    } catch (err: unknown) {
      setOrgError(err instanceof Error ? err.message : "Failed to update organization");
    }
  };

  const handleUpdateMemberRole = async (memberId: string, role: string) => {
    setOrgError(null);
    setOrgSuccess(null);
    try {
      const res = await fetch(`${API_URL}/organization/members/${memberId}`, {
        method: "PATCH",
        headers: authHeaders,
        body: JSON.stringify({ role }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to update member role");
      setOrgSuccess(`Member role updated to ${role.toUpperCase()}.`);
      await fetchOrgDetails();
    } catch (err: unknown) {
      setOrgError(err instanceof Error ? err.message : "Failed to update member role");
    }
  };

  const handleTransferOwnership = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!transferTargetId) return;
    if (!confirm("Are you sure? You will be demoted to Admin and lose owner privileges.")) return;
    setOrgError(null);
    setOrgSuccess(null);
    try {
      const res = await fetch(`${API_URL}/organization/transfer-ownership`, {
        method: "POST",
        headers: authHeaders,
        body: JSON.stringify({ member_id: transferTargetId }),
      });
      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Failed to transfer ownership");
      setOrgSuccess(data.message || "Ownership transferred successfully.");
      setTransferTargetId("");
      await fetchOrgDetails();
    } catch (err: unknown) {
      setOrgError(err instanceof Error ? err.message : "Failed to transfer ownership");
    }
  };

  const handleDeleteOrganization = async () => {
    if (!confirm("This will permanently delete the organization and all members, and uninstall its GitHub connections. Backups already stored in your archive destinations are kept. This cannot be undone. Continue?")) return;
    if (!confirm("Are you absolutely sure? Type-confirm by clicking OK once more to permanently delete.")) return;
    try {
      const res = await fetch(`${API_URL}/organization`, {
        method: "DELETE",
        headers: authHeaders,
      });
      if (res.ok) {
        setOrg(null);
        setYourRole("");
        alert("Organization deleted successfully.");
      } else {
        const data = await res.json();
        alert(data.error || "Failed to delete organization");
      }
    } catch (err) {
      console.error(err);
    }
  };

  if (authChecking && !user) {
    return (
      <div className="min-h-screen bg-slate-950 text-slate-100 flex items-center justify-center">
        <div className="flex items-center gap-3">
          <div className="w-5 h-5 border-2 border-indigo-500 border-t-transparent rounded-full animate-spin"></div>
          <span className="text-sm text-slate-400">Authenticating Vault Backup Session...</span>
        </div>
      </div>
    );
  }

  const currentSeatsUsed = org?.members?.length || 1;
  const isGoogleUser = Boolean(user?.google_id) && user?.has_password === false;
  const isSocialOnly = user?.has_password === false;
  const linkGitHub = async () => {
    setGithubLinkBusy(true);
    setGithubLinkError("");
    try {
      const response = await fetch(`${API_URL}/user/github/link`, { method: "POST", headers: authHeaders, credentials: "include" });
      const data = await response.json();
      if (!response.ok) throw new Error(data.error || "Could not link GitHub");
      window.location.assign(data.url);
    } catch (error) {
      setGithubLinkError(error instanceof Error ? error.message : "Could not link GitHub");
      setGithubLinkBusy(false);
    }
  };
  const canManageOrgSettings = yourRole === "owner" || yourRole === "admin";
  // Users with no org yet need a way to reach the "org" tab too, since
  // that's where the Create Organization form lives.
  const canAccessOrgTab = canManageOrgSettings || !org;
  const canManageMembers = yourRole === "owner" || yourRole === "admin";
  const isOwner = yourRole === "owner";
  const activeMembersForTransfer = org?.members?.filter((m) => m.status === "active" && m.role !== "owner") || [];
  // Matches models.OrgRole.CanManageCloudAccounts, which guards the GitHub endpoints.
  const canManageGitHub = yourRole === "owner" || yourRole === "admin" || yourRole === "maintainer";

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100 flex flex-col font-sans">
      {/* Top header */}
      <header className="border-b border-slate-800/80 bg-slate-900/60 backdrop-blur sticky top-0 z-40">
        <div className="max-w-7xl mx-auto px-6 h-16 flex items-center justify-between">
          <div className="flex items-center gap-3">
            <button
              onClick={() => router.push("/")}
              className="p-1.5 rounded-lg bg-slate-800 hover:bg-slate-700 text-slate-400 hover:text-white transition"
              title="Return to Public Landing Page"
            >
              <ArrowLeft className="w-4 h-4" />
            </button>
            <Link href="/" className="flex items-center">
              <Logo variant="full" height={32} className="h-8 w-auto" />
            </Link>
          </div>

          <div className="flex items-center gap-3">

            {user?.email && (
              <div className="relative" ref={userMenuRef}>
                <button
                  onClick={() => setIsUserMenuOpen((v) => !v)}
                  className="flex items-center gap-2 bg-slate-900 border border-slate-800 hover:border-slate-700 py-1 px-2.5 rounded-xl transition"
                >
                  {user.avatar_url ? (
                    <img src={user.avatar_url} alt={user.name} className="w-6 h-6 rounded-full" />
                  ) : (
                    <UserIcon className="w-4 h-4 text-slate-400" />
                  )}
                  <span className="text-xs font-medium text-slate-300 max-w-[10rem] truncate">{user.name || user.email}</span>
                  {user.mfa_enabled && (
                    <span title="MFA Enabled" className="text-[10px] bg-emerald-500/20 text-emerald-400 px-1.5 py-0.5 rounded font-bold">
                      MFA
                    </span>
                  )}
                  <ChevronDown className={`w-3.5 h-3.5 text-slate-500 transition-transform ${isUserMenuOpen ? "rotate-180" : ""}`} />
                </button>

                {isUserMenuOpen && (
                  <div className="absolute right-0 mt-2 w-56 rounded-xl border border-slate-800 bg-slate-900 shadow-xl shadow-black/40 z-50 overflow-hidden">
                    <div className="px-3.5 py-3 border-b border-slate-800">
                      <p className="text-sm font-medium text-slate-200 truncate">{user.name || "—"}</p>
                      <p className="text-xs text-slate-500 truncate">{user.email}</p>
                    </div>
                    <div className="py-1.5">
                      <button
                        onClick={() => {
                          setActiveTab("settings");
                          setIsUserMenuOpen(false);
                        }}
                        className="w-full flex items-center gap-2.5 px-3.5 py-2 text-xs font-medium text-slate-300 hover:bg-slate-800 hover:text-white transition"
                      >
                        <UserIcon className="w-3.5 h-3.5 text-slate-500" />
                        User Settings
                      </button>
                      {canAccessOrgTab && (
                        <button
                          onClick={() => {
                            setActiveTab("org");
                            setIsUserMenuOpen(false);
                          }}
                          className="w-full flex items-center gap-2.5 px-3.5 py-2 text-xs font-medium text-slate-300 hover:bg-slate-800 hover:text-white transition"
                        >
                          <Settings className="w-3.5 h-3.5 text-slate-500" />
                          {org ? "Organization Settings" : "Create Organization"}
                        </button>
                      )}
                      {user?.is_super_admin && (
                        <button
                          onClick={() => {
                            setIsUserMenuOpen(false);
                            router.push("/superadmin");
                          }}
                          className="w-full flex items-center gap-2.5 px-3.5 py-2 text-xs font-medium text-amber-400 hover:bg-slate-800 hover:text-amber-300 transition"
                        >
                          <ShieldCheck className="w-3.5 h-3.5 text-amber-500" />
                          Super Admin Console
                        </button>
                      )}
                    </div>
                    <div className="py-1.5 border-t border-slate-800">
                      <button
                        onClick={handleLogout}
                        className="w-full flex items-center gap-2.5 px-3.5 py-2 text-xs font-medium text-red-400 hover:bg-slate-800 hover:text-red-300 transition"
                      >
                        <LogOut className="w-3.5 h-3.5" />
                        Sign Out
                      </button>
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
      </header>

      {/* Main Container */}
      <main className="flex-1 max-w-7xl w-full mx-auto p-6 space-y-6">
        {/* Navigation Tabs */}
        <div className="flex items-center justify-between border-b border-slate-800 pb-2">
          <div className="flex flex-wrap gap-4">
            {[
              { id: "overview", label: "Overview", icon: Layers },
              { id: "repositories", label: "Repositories & Backups", icon: GitBranch },
              { id: "compliance", label: "Compliance & Reporting", icon: FileCheck2 },
              ...(canAccessOrgTab ? [{ id: "org", label: org ? "Organization Settings" : "Create Organization", icon: Settings }] : []),
            ].map((tab) => {
              const Icon = tab.icon;
              const isActive = activeTab === tab.id;
              return (
                <button
                  key={tab.id}
                  onClick={() => setActiveTab(tab.id as DashboardTab)}
                  className={`flex items-center gap-2 px-3 py-2 text-sm font-medium rounded-lg transition ${
                    isActive
                      ? "bg-indigo-500/10 text-indigo-400 border border-indigo-500/30"
                      : "text-slate-400 hover:text-slate-200 hover:bg-slate-900"
                  }`}
                >
                  <Icon className="w-4 h-4" />
                  {tab.label}
                </button>
              );
            })}
          </div>

        </div>

        {activeTab === "overview" && org && (
          <GitHubOverview
            token={token}
            onOpenRepositories={() => setActiveTab("repositories")}
            onOpenSettings={() => setActiveTab("org")}
          />
        )}

        {activeTab === "repositories" && org && (
          <GitHubRepositories token={token} canManage={canManageGitHub} onOpenSettings={() => setActiveTab("org")} />
        )}

        {activeTab === "compliance" && org && (
          <GitHubReporting key={org.id} token={token} canManage={canManageGitHub} />
        )}

        {(activeTab === "overview" || activeTab === "repositories" || activeTab === "compliance") && !org && (
          <div className="rounded-xl border border-slate-800 bg-slate-900/40 p-8 text-center text-sm text-slate-400">
            Create an organization first to start backing up GitHub repositories.
            <button onClick={() => setActiveTab("org")} className="ml-2 cursor-pointer font-semibold text-indigo-300 hover:text-indigo-200">
              Create organization →
            </button>
          </div>
        )}

        {/* Tab: Organization Settings (profile, GitHub connections & storage, members) */}
        {activeTab === "org" && (
          <div className="space-y-6">
            {!org ? (
              <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-8 max-w-xl mx-auto text-center space-y-4">
                <div className="h-12 w-12 rounded-2xl bg-indigo-500/10 border border-indigo-500/20 text-indigo-400 flex items-center justify-center mx-auto">
                  <Building2 className="w-6 h-6" />
                </div>
                <div>
                  <h3 className="text-lg font-bold text-white">Create your Organization Workspace</h3>
                  <p className="text-xs text-slate-400 mt-1">
                    Set up an organization to connect GitHub, back up repositories to customer-owned archive storage, invite team members with fine-grained roles,.
                  </p>
                </div>
                <form onSubmit={handleCreateOrg} className="flex gap-2 pt-2">
                  <input
                    type="text"
                    required
                    value={newOrgName}
                    onChange={(e) => setNewOrgName(e.target.value)}
                    placeholder="e.g. Acme Corporation"
                    className="flex-1 bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                  />
                  <button
                    type="submit"
                    className="px-4 py-2 bg-indigo-600 hover:bg-indigo-500 text-xs font-semibold text-white rounded-lg transition flex items-center gap-1.5"
                  >
                    <Plus className="w-4 h-4" />
                    Create Org
                  </button>
                </form>
                {orgError && <div className="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-400 text-xs">{orgError}</div>}
              </div>
            ) : (
              <>
              {/* Organization Profile & Settings */}
              <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-6 space-y-5">
                <div className="flex justify-between items-start border-b border-slate-800 pb-4">
                  <div className="flex items-center gap-3">
                    <div className="h-10 w-10 rounded-xl bg-indigo-500/10 border border-indigo-500/20 text-indigo-400 flex items-center justify-center shrink-0">
                      <Building2 className="w-5 h-5" />
                    </div>
                    <div>
                      <h3 className="font-semibold text-base text-white">Organization Profile</h3>
                      <p className="text-xs text-slate-400 mt-0.5">
                        View and manage your workspace identity and public details.
                      </p>
                    </div>
                  </div>
                  {canManageOrgSettings && !isEditingOrg && (
                    <button
                      onClick={handleStartEditOrg}
                      className="flex items-center gap-1.5 px-3 py-1.5 bg-slate-800 hover:bg-slate-700 border border-slate-700 text-slate-200 text-xs font-semibold rounded-lg transition"
                    >
                      <Settings className="w-3.5 h-3.5" /> Edit Details
                    </button>
                  )}
                </div>

                {isEditingOrg ? (
                  <form onSubmit={handleSaveOrgSettings} className="space-y-4">
                    <div>
                      <label className="block text-xs font-medium text-slate-400 mb-1">Organization Name</label>
                      <input
                        type="text"
                        required
                        value={editOrgName}
                        onChange={(e) => setEditOrgName(e.target.value)}
                        className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-slate-400 mb-1">Description</label>
                      <textarea
                        value={editOrgDescription}
                        onChange={(e) => setEditOrgDescription(e.target.value)}
                        rows={2}
                        placeholder="A short description of your organization"
                        className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                      />
                    </div>
                    <div>
                      <label className="block text-xs font-medium text-slate-400 mb-1">Website</label>
                      <input
                        type="text"
                        value={editOrgWebsite}
                        onChange={(e) => setEditOrgWebsite(e.target.value)}
                        placeholder="https://acme.com"
                        className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                      />
                    </div>
                    <div className="flex gap-2">
                      <button
                        type="submit"
                        className="px-4 py-2 bg-indigo-600 hover:bg-indigo-500 text-xs font-semibold text-white rounded-lg transition"
                      >
                        Save Changes
                      </button>
                      <button
                        type="button"
                        onClick={() => setIsEditingOrg(false)}
                        className="px-4 py-2 bg-slate-800 hover:bg-slate-700 border border-slate-700 text-xs font-semibold text-slate-300 rounded-lg transition"
                      >
                        Cancel
                      </button>
                    </div>
                  </form>
                ) : (
                  <div className="grid grid-cols-1 md:grid-cols-3 gap-4 text-xs">
                    <div>
                      <div className="text-slate-500 uppercase font-semibold tracking-wide mb-1">Name</div>
                      <div className="text-slate-200 font-medium">{org?.name}</div>
                    </div>
                    <div>
                      <div className="text-slate-500 uppercase font-semibold tracking-wide mb-1">Website</div>
                      <div className="text-slate-200 font-medium">{org?.website || "—"}</div>
                    </div>
                    <div>
                      <div className="text-slate-500 uppercase font-semibold tracking-wide mb-1">Created</div>
                      <div className="text-slate-200 font-medium">
                        {org?.created_at ? new Date(org.created_at).toLocaleDateString() : "—"}
                      </div>
                    </div>
                    <div className="md:col-span-3">
                      <div className="text-slate-500 uppercase font-semibold tracking-wide mb-1">Description</div>
                      <div className="text-slate-300">{org?.description || "No description added yet."}</div>
                    </div>
                  </div>
                )}
              </div>

              <GitHubConnections
                token={token}
                canManage={canManageGitHub}
                initialNotice={githubInstallResult === "success" ? "GitHub account connected. Configure its archive storage below, then choose repositories under Repositories & Backups." : undefined}
                initialError={
                  githubInstallResult === "error"
                    ? "The GitHub installation could not be linked. Start the installation again or contact support."
                    : undefined
                }
              />

              {/* Team members and permissions */}
              <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-6 space-y-6">
                <div className="flex justify-between items-center border-b border-slate-800 pb-4">
                  <div>
                    <h3 className="font-semibold text-base text-white">Team Members & Access Control</h3>
                    <p className="text-xs text-slate-400 mt-1">
                      Workspace: <span className="font-medium text-slate-200">{org?.name}</span> ·
                      Members: <span className="font-bold text-white">{currentSeatsUsed}</span>
                    </p>
                  </div>
                  <div className="text-right">
                    <div className="text-xs text-slate-400">Package Seat Limits:</div>
                    <div className="text-xs font-medium text-slate-300">
                      Free: 10 · Growth: 20 · Unlimited: 100
                    </div>
                  </div>
                </div>

                {canManageMembers && (
                <form onSubmit={handleInviteMember} className="flex gap-3 items-end">
                  <div className="flex-1">
                    <label className="block text-xs font-medium text-slate-400 mb-1">Invite Member by Email</label>
                    <input
                      type="email"
                      required
                      value={inviteEmail}
                      onChange={(e) => setInviteEmail(e.target.value)}
                      placeholder="colleague@company.com"
                      className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div className="w-44">
                    <label className="block text-xs font-medium text-slate-400 mb-1">Role Permission</label>
                    <select
                      value={inviteRole}
                      onChange={(e) => {
                        const role = e.target.value;
                        if (role === "admin" || role === "maintainer" || role === "viewer") setInviteRole(role);
                      }}
                      className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none"
                    >
                      <option value="viewer">Viewer (Read-only)</option>
                      <option value="maintainer">Maintainer (Backups)</option>
                      <option value="admin">Admin (Full Access)</option>
                    </select>
                  </div>
                  <button
                    type="submit"
                    className="px-4 py-2 bg-indigo-600 hover:bg-indigo-500 disabled:bg-slate-800 disabled:text-slate-600 text-xs font-semibold text-white rounded-lg transition"
                  >
                    <UserPlus className="w-3.5 h-3.5 inline mr-1" />
                    Invite Member
                  </button>
                </form>
                )}

                {orgError && <div className="p-3 rounded-lg bg-rose-500/10 border border-rose-500/20 text-rose-400 text-xs">{orgError}</div>}
                {orgSuccess && <div className="p-3 rounded-lg bg-emerald-500/10 border border-emerald-500/20 text-emerald-400 text-xs">{orgSuccess}</div>}

                {/* Members Table */}
                <div className="border border-slate-800 rounded-lg overflow-hidden">
                  <table className="w-full text-left text-xs text-slate-300">
                    <thead className="bg-slate-900 text-slate-400 uppercase border-b border-slate-800">
                      <tr>
                        <th className="px-4 py-3">Member</th>
                        <th className="px-4 py-3">Email</th>
                        <th className="px-4 py-3">Role</th>
                        <th className="px-4 py-3">Join Status</th>
                        <th className="px-4 py-3">MFA Security</th>
                        <th className="px-4 py-3 text-right">Actions</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-slate-800/60">
                      {org?.members?.map((m) => {
                        const isPending = m.status === "pending";
                        const isGoogleMember = Boolean(m.user?.google_id);
                        const isMfaActive = Boolean(m.user?.mfa_enabled);

                        return (
                          <tr key={m.id} className="hover:bg-slate-800/20">
                            <td className="px-4 py-3 font-medium text-white">{m.user?.name || "Invited User"}</td>
                            <td className="px-4 py-3 text-slate-400">{m.user?.email}</td>
                            <td className="px-4 py-3 uppercase font-semibold text-[10px]">
                              {canManageMembers && m.role !== "owner" && m.user_id !== user?.id ? (
                                <select
                                  value={m.role}
                                  onChange={(e) => handleUpdateMemberRole(m.id, e.target.value)}
                                  className={`px-2 py-1 rounded font-mono text-[10px] uppercase bg-slate-950 border focus:outline-none ${
                                    m.role === "admin"
                                      ? "border-indigo-500/30 text-indigo-400"
                                      : m.role === "maintainer"
                                      ? "border-sky-500/30 text-sky-400"
                                      : "border-slate-700 text-slate-400"
                                  }`}
                                >
                                  {isOwner && <option value="admin">Admin</option>}
                                  <option value="maintainer">Maintainer</option>
                                  <option value="viewer">Viewer</option>
                                </select>
                              ) : (
                                <span
                                  className={`px-2 py-0.5 rounded font-mono ${
                                    m.role === "owner"
                                      ? "bg-purple-500/10 text-purple-400 border border-purple-500/20"
                                      : m.role === "admin"
                                      ? "bg-indigo-500/10 text-indigo-400 border border-indigo-500/20"
                                      : m.role === "maintainer"
                                      ? "bg-sky-500/10 text-sky-400 border border-sky-500/20"
                                      : "bg-slate-800 text-slate-400"
                                  }`}
                                >
                                  {m.role}
                                </span>
                              )}
                            </td>
                            <td className="px-4 py-3">
                              {isPending ? (
                                <span className="inline-flex items-center gap-1 text-[11px] bg-amber-500/10 text-amber-400 border border-amber-500/20 px-2 py-0.5 rounded-full font-medium">
                                  <Clock className="w-3 h-3" /> Pending Verification
                                </span>
                              ) : (
                                <span className="inline-flex items-center gap-1 text-[11px] bg-emerald-500/10 text-emerald-400 border border-emerald-500/20 px-2 py-0.5 rounded-full font-medium">
                                  <CheckCircle2 className="w-3 h-3" /> Active
                                </span>
                              )}
                            </td>
                            <td className="px-4 py-3">
                              {isGoogleMember ? (
                                <span className="text-[10px] font-bold bg-sky-500/10 text-sky-400 border border-sky-500/20 px-2 py-0.5 rounded">
                                  Google SSO
                                </span>
                              ) : isMfaActive ? (
                                <span className="text-[10px] font-bold bg-emerald-500/10 text-emerald-400 border border-emerald-500/20 px-2 py-0.5 rounded">
                                  MFA Enabled
                                </span>
                              ) : (
                                <span className="text-[10px] font-medium text-slate-500 bg-slate-900 border border-slate-800 px-2 py-0.5 rounded">
                                  MFA Disabled
                                </span>
                              )}
                            </td>
                            <td className="px-4 py-3 text-right">
                              <div className="flex items-center justify-end gap-2">
                                {isPending && (
                                  <button
                                    onClick={() => handleResendInvite(m.id)}
                                    className="flex items-center gap-1 px-2 py-1 bg-indigo-500/10 hover:bg-indigo-500/20 border border-indigo-500/30 text-indigo-400 rounded text-xs font-medium transition"
                                    title="Resend invitation to user"
                                  >
                                    <Send className="w-3 h-3" /> Resend Invite
                                  </button>
                                )}
                                {m.role !== "owner" && m.user_id !== user?.id && canManageMembers && (
                                  <button
                                    onClick={() => handleRemoveMember(m.id)}
                                    className="text-slate-500 hover:text-rose-400 p-1 transition"
                                    title="Remove Member"
                                  >
                                    <Trash2 className="w-4 h-4" />
                                  </button>
                                )}
                              </div>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              </div>

              {/* Danger Zone: Ownership Transfer & Organization Deletion (Owner Only) */}
              {isOwner && (
                <div className="bg-rose-500/5 border border-rose-500/20 rounded-xl p-6 space-y-6">
                  <div className="flex items-center gap-2 border-b border-rose-500/20 pb-4">
                    <AlertCircle className="w-4 h-4 text-rose-400" />
                    <h3 className="font-semibold text-base text-rose-300">Danger Zone</h3>
                  </div>

                  <div className="flex flex-col md:flex-row md:items-end gap-3 justify-between">
                    <div className="flex-1">
                      <div className="text-sm font-medium text-white">Transfer Ownership</div>
                      <p className="text-xs text-slate-400 mt-1">
                        Hand off full control of this organization to another active member. You will be demoted to Admin.
                      </p>
                    </div>
                    <form onSubmit={handleTransferOwnership} className="flex gap-2">
                      <select
                        value={transferTargetId}
                        onChange={(e) => setTransferTargetId(e.target.value)}
                        required
                        className="bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none min-w-[200px]"
                      >
                        <option value="">Select a member…</option>
                        {activeMembersForTransfer.map((m) => (
                          <option key={m.id} value={m.id}>
                            {m.user?.name || m.user?.email} ({m.role})
                          </option>
                        ))}
                      </select>
                      <button
                        type="submit"
                        disabled={!transferTargetId}
                        className="px-4 py-2 bg-rose-600/80 hover:bg-rose-600 disabled:bg-slate-800 disabled:text-slate-600 text-xs font-semibold text-white rounded-lg transition whitespace-nowrap"
                      >
                        Transfer
                      </button>
                    </form>
                  </div>

                  <div className="flex flex-col md:flex-row md:items-center gap-3 justify-between border-t border-rose-500/10 pt-5">
                    <div className="flex-1">
                      <div className="text-sm font-medium text-white">Delete Organization</div>
                      <p className="text-xs text-slate-400 mt-1">
                        Permanently deletes this organization and all team memberships, and uninstalls its GitHub connections. Backups already in your archive destinations are kept. This cannot be undone.
                      </p>
                    </div>
                    <button
                      onClick={handleDeleteOrganization}
                      className="px-4 py-2 bg-rose-600 hover:bg-rose-500 text-xs font-semibold text-white rounded-lg transition whitespace-nowrap"
                    >
                      <Trash2 className="w-3.5 h-3.5 inline mr-1.5" />
                      Delete Organization
                    </button>
                  </div>
                </div>
              )}
              </>
            )}
          </div>
        )}

        {/* Tab: User Settings */}
        {activeTab === "settings" && (
          <div className="space-y-6 max-w-3xl">
            {/* Profile */}
            <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-6 space-y-4">
              <div className="flex items-center gap-3">
                <div className="h-10 w-10 rounded-xl bg-indigo-500/10 border border-indigo-500/20 text-indigo-400 flex items-center justify-center shrink-0">
                  <UserIcon className="w-5 h-5" />
                </div>
                <div>
                  <h3 className="font-semibold text-base text-white">Profile</h3>
                  <p className="text-xs text-slate-400 mt-0.5">Your personal account details.</p>
                </div>
              </div>

              {isEditingProfile ? (
                <form onSubmit={handleSaveProfile} className="space-y-3">
                  <div>
                    <label className="text-xs font-medium text-slate-400">Full Name</label>
                    <input
                      type="text"
                      required
                      value={profileName}
                      onChange={(e) => setProfileName(e.target.value)}
                      className="mt-1 w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="text-xs font-medium text-slate-400">Email</label>
                    <input
                      type="email"
                      disabled
                      value={user?.email || ""}
                      className="mt-1 w-full bg-slate-950/50 border border-slate-800 rounded-lg px-3 py-2 text-xs text-slate-500 cursor-not-allowed"
                    />
                    <p className="text-[10px] text-slate-500 mt-1">Contact support to change your account email.</p>
                  </div>
                  {profileMsg && (
                    <div className={`text-xs p-2 rounded ${profileMsg.type === "success" ? "text-emerald-400 bg-emerald-500/10" : "text-rose-400 bg-rose-500/10"}`}>
                      {profileMsg.text}
                    </div>
                  )}
                  <div className="flex justify-end gap-2">
                    <button
                      type="button"
                      onClick={() => setIsEditingProfile(false)}
                      className="px-3 py-1.5 border border-slate-700 rounded-lg text-xs text-slate-300"
                    >
                      Cancel
                    </button>
                    <button
                      type="submit"
                      disabled={profileSaving}
                      className="px-4 py-1.5 bg-indigo-600 hover:bg-indigo-500 disabled:opacity-50 text-xs font-semibold rounded-lg text-white"
                    >
                      {profileSaving ? "Saving…" : "Save Changes"}
                    </button>
                  </div>
                </form>
              ) : (
                <div className="flex items-center justify-between">
                  <div className="flex items-center gap-3">
                    {user?.avatar_url ? (
                      <img src={user.avatar_url} alt="avatar" className="w-10 h-10 rounded-full" />
                    ) : (
                      <div className="w-10 h-10 rounded-full bg-slate-800 flex items-center justify-center text-sm font-semibold text-slate-300">
                        {(user?.name || user?.email || "?").charAt(0).toUpperCase()}
                      </div>
                    )}
                    <div>
                      <div className="text-sm font-medium text-white">{user?.name || "—"}</div>
                      <div className="text-xs text-slate-400">{user?.email}</div>
                    </div>
                  </div>
                  <button
                    onClick={handleStartEditProfile}
                    className="px-3 py-1.5 border border-slate-700 hover:border-slate-600 rounded-lg text-xs text-slate-300"
                  >
                    Edit Profile
                  </button>
                </div>
              )}
              {!isEditingProfile && profileMsg && (
                <div className={`text-xs p-2 rounded ${profileMsg.type === "success" ? "text-emerald-400 bg-emerald-500/10" : "text-rose-400 bg-rose-500/10"}`}>
                  {profileMsg.text}
                </div>
              )}
            </div>

            <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-6 space-y-3">
              <h3 className="font-semibold text-base text-white">GitHub sign-in</h3>
              <p className="text-xs text-slate-400">{user?.github_id ? "GitHub is linked to your Vault Backup account." : "Link your GitHub identity to sign in without a Vault Backup password. This is separate from installing the backup App."}</p>
              {!user?.github_id && <button onClick={() => void linkGitHub()} disabled={githubLinkBusy} className="px-4 py-2 bg-indigo-600 hover:bg-indigo-500 disabled:opacity-50 text-xs font-semibold rounded-lg text-white">{githubLinkBusy ? "Connecting…" : "Link GitHub"}</button>}
              {githubLinkError && <p role="alert" className="text-xs text-rose-400">{githubLinkError}</p>}
            </div>

            {/* Password */}
            <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-6 space-y-4">
              <div className="flex items-center gap-3">
                <div className="h-10 w-10 rounded-xl bg-indigo-500/10 border border-indigo-500/20 text-indigo-400 flex items-center justify-center shrink-0">
                  <KeyRound className="w-5 h-5" />
                </div>
                <div>
                  <h3 className="font-semibold text-base text-white">Password</h3>
                  <p className="text-xs text-slate-400 mt-0.5">
                    {isSocialOnly
                      ? "Your account uses social sign-in. Manage your password with your sign-in provider."
                      : "Change the password used to sign in to Vault Backup."}
                  </p>
                </div>
              </div>

              {!isSocialOnly && (
                <form onSubmit={handleChangePassword} className="space-y-3">
                  <div>
                    <label className="text-xs font-medium text-slate-400">Current Password</label>
                    <input
                      type="password"
                      required
                      value={currentPassword}
                      onChange={(e) => setCurrentPassword(e.target.value)}
                      className="mt-1 w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                    <div>
                      <label className="text-xs font-medium text-slate-400">New Password</label>
                      <input
                        type="password"
                        required
                        minLength={6}
                        value={newPassword}
                        onChange={(e) => setNewPassword(e.target.value)}
                        className="mt-1 w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                      />
                    </div>
                    <div>
                      <label className="text-xs font-medium text-slate-400">Confirm New Password</label>
                      <input
                        type="password"
                        required
                        minLength={6}
                        value={confirmNewPassword}
                        onChange={(e) => setConfirmNewPassword(e.target.value)}
                        className="mt-1 w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                      />
                    </div>
                  </div>
                  {passwordMsg && (
                    <div className={`text-xs p-2 rounded ${passwordMsg.type === "success" ? "text-emerald-400 bg-emerald-500/10" : "text-rose-400 bg-rose-500/10"}`}>
                      {passwordMsg.text}
                    </div>
                  )}
                  <div className="flex justify-end">
                    <button
                      type="submit"
                      disabled={passwordSaving}
                      className="px-4 py-1.5 bg-indigo-600 hover:bg-indigo-500 disabled:opacity-50 text-xs font-semibold rounded-lg text-white"
                    >
                      {passwordSaving ? "Updating…" : "Update Password"}
                    </button>
                  </div>
                </form>
              )}
            </div>

            {/* MFA */}
            <div className="bg-slate-900/40 border border-slate-800 rounded-xl p-6">
              <div className="flex items-start justify-between gap-4">
                <div className="flex items-start gap-3">
                  <div className="h-10 w-10 rounded-xl bg-indigo-500/10 border border-indigo-500/20 text-indigo-400 flex items-center justify-center shrink-0">
                    <Lock className="w-5 h-5" />
                  </div>
                  <div className="space-y-1">
                    <h3 className="font-semibold text-base text-white">Two-Factor Authentication (MFA / TOTP)</h3>
                    <p className="text-xs text-slate-400">
                      {isGoogleUser
                        ? "Your account is linked to Google SSO. Two-factor authentication is handled directly by your Google Account security."
                        : "Protect your Vault Backup account with Google Authenticator, Authy, or 1Password. GitHub sign-in also requires this code when MFA is enabled."}
                    </p>
                    {!isGoogleUser && (
                      <span
                        className={`inline-flex items-center gap-1 mt-1 px-2 py-0.5 rounded text-[10px] font-semibold uppercase border ${
                          user?.mfa_enabled
                            ? "bg-emerald-500/10 text-emerald-400 border-emerald-500/20"
                            : "bg-slate-800 text-slate-400 border-slate-700"
                        }`}
                      >
                        {user?.mfa_enabled ? <CheckCircle2 className="w-3 h-3" /> : <AlertCircle className="w-3 h-3" />}
                        {user?.mfa_enabled ? "Enabled" : "Disabled"}
                      </span>
                    )}
                  </div>
                </div>

                {!isGoogleUser && (
                  <div className="shrink-0">
                    {user?.mfa_enabled ? (
                      <button
                        onClick={handleDisableMfa}
                        className="px-3 py-1.5 bg-rose-500/10 hover:bg-rose-500/20 border border-rose-500/30 text-rose-400 text-xs font-semibold rounded-lg transition"
                      >
                        Disable MFA
                      </button>
                    ) : (
                      <button
                        onClick={handleStartMfaSetup}
                        className="px-3 py-1.5 bg-indigo-600 hover:bg-indigo-500 text-white text-xs font-semibold rounded-lg shadow-sm transition"
                      >
                        Set Up MFA
                      </button>
                    )}
                  </div>
                )}
              </div>
            </div>

          </div>
        )}
      </main>

      {/* MFA Setup QR Modal */}
      {isMfaModalOpen && mfaSetupData && (
        <div className="fixed inset-0 bg-black/80 backdrop-blur-sm z-50 flex items-center justify-center p-4">
          <div className="bg-slate-900 border border-slate-800 rounded-2xl max-w-sm w-full p-6 space-y-4 shadow-2xl text-center">
            <h3 className="text-base font-bold text-white">Scan with Authenticator App</h3>
            <p className="text-xs text-slate-400">
              Scan this QR code with Google Authenticator, Authy, or 1Password.
            </p>

            <div className="flex justify-center p-2 bg-white rounded-xl inline-block mx-auto">
              <img src={mfaSetupData.qr_code_url} alt="MFA QR Code" className="w-44 h-44" />
            </div>

            <div className="text-xs font-mono bg-slate-950 p-2 rounded border border-slate-800 text-slate-400">
              Secret: {mfaSetupData.secret}
            </div>

            <form onSubmit={handleVerifyAndEnableMfa} className="space-y-3 pt-2">
              <input
                type="text"
                required
                maxLength={6}
                value={mfaVerifyCode}
                onChange={(e) => setMfaVerifyCode(e.target.value)}
                placeholder="6-digit code"
                className="w-full text-center tracking-widest text-sm font-mono bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-white"
              />

              {mfaMsg && (
                <div className={`text-xs p-2 rounded ${mfaMsg.type === "success" ? "text-emerald-400 bg-emerald-500/10" : "text-rose-400 bg-rose-500/10"}`}>
                  {mfaMsg.text}
                </div>
              )}

              <div className="flex justify-end gap-2">
                <button
                  type="button"
                  onClick={() => setIsMfaModalOpen(false)}
                  className="px-3 py-1.5 border border-slate-700 rounded-lg text-xs text-slate-300"
                >
                  Cancel
                </button>
                <button
                  type="submit"
                  className="px-4 py-1.5 bg-indigo-600 hover:bg-indigo-500 text-xs font-semibold rounded-lg text-white"
                >
                  Confirm & Enable
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

    </div>
  );
}
