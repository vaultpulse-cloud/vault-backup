"use client";

import React, { useState, useEffect } from "react";
import { useRouter } from "next/navigation";
import { GitBranch, LogIn } from "lucide-react";

const API_URL = process.env.NEXT_PUBLIC_API_URL || "/api/v1";

export default function LandingPage() {
  const router = useRouter();
  const [token, setToken] = useState<string>("");
  const [user, setUser] = useState<{ name?: string } | null>(null);

  // Auth Modal State
  const [isAuthModalOpen, setIsAuthModalOpen] = useState(false);
  const [authMode, setAuthMode] = useState<"login" | "register">("login");
  const [authEmail, setAuthEmail] = useState("");
  const [authPassword, setAuthPassword] = useState("");
  const [authConfirmPassword, setAuthConfirmPassword] = useState("");
  const [authName, setAuthName] = useState("");
  const [invitationToken, setInvitationToken] = useState("");
  const [mfaCodePrompt, setMfaCodePrompt] = useState(false);
  const [githubMFAPrompt, setGithubMFAPrompt] = useState(false);
  const [mfaCodeInput, setMfaCodeInput] = useState("");
  const [authError, setAuthError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);

  /* Fragment and local storage data are available only in the browser. */
  useEffect(() => {
    if (typeof window !== "undefined") {
      const urlParams = new URLSearchParams(window.location.search);
      const fragmentParams = new URLSearchParams(window.location.hash.slice(1));
      const invitation = fragmentParams.get("invitation");
      if (invitation) {
        // eslint-disable-next-line react-hooks/set-state-in-effect
        setInvitationToken(invitation);
        setAuthEmail(fragmentParams.get("email") || "");
        setAuthMode("register");
        setIsAuthModalOpen(true);
        window.history.replaceState({}, document.title, window.location.pathname);
      }
      const githubError = urlParams.get("auth_error");
      if (githubError || urlParams.get("github_mfa") === "1") {
        setAuthMode("login");
        setIsAuthModalOpen(true);
        setAuthError(githubError);
        setGithubMFAPrompt(urlParams.get("github_mfa") === "1");
        setMfaCodePrompt(urlParams.get("github_mfa") === "1");
        window.history.replaceState({}, document.title, window.location.pathname);
      }
      const urlToken = new URLSearchParams(window.location.hash.slice(1)).get("token") || urlParams.get("token");
      if (urlToken) {
        localStorage.setItem("vaultpulse_token", urlToken);
        setToken(urlToken);
        window.history.replaceState({}, document.title, window.location.pathname);
        router.push("/dashboard");
      } else {
        const stored = localStorage.getItem("vaultpulse_token") || "";
        setToken(stored);
        if (stored) {
          fetch(`${API_URL}/user/me`, {
            headers: { Authorization: `Bearer ${stored}` },
          })
            .then((res) => (res.ok ? res.json() : null))
            .then((data) => {
              if (data && data.user) setUser(data.user);
            })
            .catch(() => {});
        }
      }
    }
  }, [router]);

  const handleAuthSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    setAuthError(null);
    if (authMode === "register" && authPassword !== authConfirmPassword) {
      setAuthError("Passwords do not match.");
      return;
    }
    setLoading(true);

    try {
      const endpoint = githubMFAPrompt ? "/auth/github/mfa" : authMode === "register" ? "/auth/register" : "/auth/login";
      const payload: { email: string; password: string; name?: string; mfa_code?: string; code?: string; invitation_token?: string } = {
        email: authEmail,
        password: authPassword,
      };

      if (authMode === "register") {
        payload.name = authName;
        if (invitationToken) payload.invitation_token = invitationToken;
      }

      if (mfaCodePrompt) {
        payload.mfa_code = mfaCodeInput;
      }
      if (githubMFAPrompt) {
        payload.code = mfaCodeInput;
      }

      const res = await fetch(`${API_URL}${endpoint}`, {
        method: "POST",
        credentials: "include",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload),
      });

      const data = await res.json();
      if (!res.ok) throw new Error(data.error || "Authentication failed");

      if (data.mfa_required) {
        setMfaCodePrompt(true);
        setLoading(false);
        return;
      }

      if (data.token) {
        localStorage.setItem("vaultpulse_token", data.token);
        setToken(data.token);
        setIsAuthModalOpen(false);
        router.push("/dashboard");
      }
    } catch (err: unknown) {
      if (err instanceof Error) {
        setAuthError(err.message);
      } else {
        setAuthError("An unexpected error occurred");
      }
    } finally {
      setLoading(false);
    }
  };

  return (
    <div className="min-h-screen bg-slate-950 text-slate-100">
      <header className="border-b border-slate-800">
        <div className="mx-auto flex max-w-6xl items-center justify-between px-6 py-5">
          <span className="text-lg font-bold">Vault Backup</span>
          {token ? <button className="rounded-lg bg-indigo-600 px-4 py-2 text-sm" onClick={() => router.push("/dashboard")}>Open dashboard{user?.name ? ` · ${user.name}` : ""}</button> :
            <button className="rounded-lg bg-indigo-600 px-4 py-2 text-sm" onClick={() => { setAuthMode("login"); setIsAuthModalOpen(true); }}>Sign in</button>}
        </div>
      </header>
      <main className="mx-auto max-w-6xl space-y-20 px-6 py-16">
        <section className="max-w-3xl space-y-6">
          <p className="text-sm font-semibold uppercase tracking-widest text-indigo-300">Self-hosted · Apache 2.0 licensed</p>
          <h1 className="text-4xl font-bold leading-tight md:text-5xl">GitHub repository backups, on your infrastructure.</h1>
          <p className="text-lg text-slate-300">Run Vault Backup yourself, connect a GitHub App, and store repository archives in your own Amazon S3 bucket or Azure Blob container.</p>
          <div className="flex flex-wrap gap-3">
            {token ? <button className="rounded-lg bg-indigo-600 px-5 py-3" onClick={() => router.push("/dashboard")}>Go to dashboard</button> : <button className="rounded-lg bg-indigo-600 px-5 py-3" onClick={() => { setAuthMode("register"); setIsAuthModalOpen(true); }}>Create account</button>}
            <a className="rounded-lg border border-slate-600 px-5 py-3" href="#setup">Self-hosting overview</a>
          </div>
        </section>
        <section className="grid gap-5 md:grid-cols-3">
          <div className="rounded-xl border border-slate-800 p-6"><h2 className="font-semibold">Back up Git history</h2><p className="mt-2 text-sm text-slate-400">Select repositories for daily or manual backups, including branches, tags and Git LFS objects.</p></div>
          <div className="rounded-xl border border-slate-800 p-6"><h2 className="font-semibold">Use your own storage</h2><p className="mt-2 text-sm text-slate-400">Configure S3 or Azure Blob per connection. You control access, storage and retention.</p></div>
          <div className="rounded-xl border border-slate-800 p-6"><h2 className="font-semibold">Restore and monitor</h2><p className="mt-2 text-sm text-slate-400">Review backup history and restore Git data to an eligible empty repository or a new organization repository.</p></div>
        </section>
        <section id="setup" className="space-y-4 rounded-xl border border-slate-800 p-6">
          <h2 className="text-2xl font-bold">Run it yourself</h2>
          <ol className="list-decimal space-y-2 pl-5 text-slate-300"><li>Deploy the application and PostgreSQL on your infrastructure.</li><li>Create a GitHub App and configure its credentials and callback URLs.</li><li>Sign in, create a workspace, connect GitHub and configure archive storage.</li><li>Select repositories and run a test backup and restore.</li></ol>
          <p className="text-sm text-slate-400">See the project README for Docker, Helm, secrets and GitHub App setup. GitHub repository settings, secrets and branch protections are not restored; test your recovery process regularly.</p>
        </section>
      </main>
      <footer className="border-t border-slate-800 px-6 py-8 text-center text-sm text-slate-400">Vault Backup · Apache License 2.0</footer>
      {/* Auth Modal (Sign In / Register / MFA Challenge) */}
      {isAuthModalOpen && (
        <div className="fixed inset-0 bg-black/80 backdrop-blur-sm z-50 flex items-center justify-center p-4">
          <div className="bg-slate-900 border border-slate-800 rounded-2xl max-w-md w-full p-6 space-y-4 shadow-2xl">
            <div className="flex justify-between items-center">
              <h3 className="text-lg font-bold text-white">
                {mfaCodePrompt ? "Enter Two-Factor Code" : authMode === "login" ? "Sign In to Vault Backup" : "Create Account"}
              </h3>
              <button onClick={() => setIsAuthModalOpen(false)} className="text-slate-400 hover:text-white font-bold text-lg">
                &times;
              </button>
            </div>

            {/* Google OAuth Option */}
            {!mfaCodePrompt && (
              <div className="space-y-3">
                <a
                  href={`${API_URL}/auth/github/login`}
                  className="flex items-center justify-center gap-2 w-full py-2.5 px-4 bg-slate-800 hover:bg-slate-700 text-slate-200 text-xs font-semibold rounded-lg border border-slate-700 transition"
                >
                  <GitBranch className="w-4 h-4" />
                  Continue with GitHub
                </a>
                <a
                  href={`${API_URL}/auth/google/login`}
                  className="flex items-center justify-center gap-2 w-full py-2.5 px-4 bg-slate-800 hover:bg-slate-700 text-slate-200 text-xs font-semibold rounded-lg border border-slate-700 transition"
                >
                  <LogIn className="w-4 h-4 text-indigo-400" />
                  Continue with Google SSO
                </a>
                <div className="flex items-center gap-2 text-slate-600 text-xs my-2">
                  <div className="h-px bg-slate-800 flex-1" />
                  <span>or email credentials</span>
                  <div className="h-px bg-slate-800 flex-1" />
                </div>
              </div>
            )}

            <form onSubmit={handleAuthSubmit} className="space-y-3">
              {invitationToken && !mfaCodePrompt && <p className="text-xs text-indigo-300">You have an organization invitation. Create your account below, or sign in using the invited email to join.</p>}
              {mfaCodePrompt ? (
                <div>
                  <label className="block text-xs font-medium text-slate-400 mb-1">6-Digit Authenticator Code</label>
                  <input
                    type="text"
                    required
                    maxLength={6}
                    autoFocus
                    value={mfaCodeInput}
                    onChange={(e) => setMfaCodeInput(e.target.value)}
                    placeholder="123456"
                    className="w-full text-center tracking-widest text-lg font-mono bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-white focus:outline-none focus:border-indigo-500"
                  />
                </div>
              ) : (
                <>
                  {authMode === "register" && (
                    <>
                      <div>
                        <label className="block text-xs font-medium text-slate-400 mb-1">Full Name</label>
                        <input
                          type="text"
                          required
                          value={authName}
                          onChange={(e) => setAuthName(e.target.value)}
                          placeholder="Jane Doe"
                          className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                        />
                      </div>
                    </>
                  )}
                  <div>
                    <label className="block text-xs font-medium text-slate-400 mb-1">Email</label>
                    <input
                      type="email"
                      required
                      value={authEmail}
                      onChange={(e) => setAuthEmail(e.target.value)}
                      placeholder="name@company.com"
                      className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label htmlFor="auth-password" className="block text-xs font-medium text-slate-400 mb-1">Password</label>
                    <input
                      id="auth-password"
                      type="password"
                      required
                      minLength={authMode === "register" ? 6 : undefined}
                      autoComplete={authMode === "register" ? "new-password" : "current-password"}
                      value={authPassword}
                      onChange={(e) => setAuthPassword(e.target.value)}
                      placeholder="••••••••"
                      className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                    />
                  </div>
                  {authMode === "register" && (
                    <div>
                      <label htmlFor="auth-confirm-password" className="block text-xs font-medium text-slate-400 mb-1">Confirm Password</label>
                      <input
                        id="auth-confirm-password"
                        type="password"
                        required
                        minLength={6}
                        autoComplete="new-password"
                        value={authConfirmPassword}
                        onChange={(e) => setAuthConfirmPassword(e.target.value)}
                        placeholder="Re-enter your password"
                        className="w-full bg-slate-950 border border-slate-700 rounded-lg px-3 py-2 text-xs text-white focus:outline-none focus:border-indigo-500"
                      />
                      <p className="mt-2 text-xs text-slate-500">You can create or join an organization from your dashboard after signing up.</p>
                    </div>
                  )}
                </>
              )}

              {authError && <div role="alert" className="text-xs text-rose-400 bg-rose-500/10 p-2 rounded">{authError}</div>}

              <button
                type="submit"
                disabled={loading}
                className="w-full py-2.5 bg-indigo-600 hover:bg-indigo-500 text-xs font-semibold rounded-lg text-white transition"
              >
                {loading ? "Verifying..." : mfaCodePrompt ? "Verify MFA & Sign In" : authMode === "login" ? "Sign In" : "Create Account"}
              </button>

              {!mfaCodePrompt && (
                <div className="text-center pt-2">
                  <button
                    type="button"
                    onClick={() => {
                      setAuthMode(authMode === "login" ? "register" : "login");
                      setAuthConfirmPassword("");
                      setAuthError(null);
                    }}
                    className="text-xs text-indigo-400 hover:underline"
                  >
                    {authMode === "login" ? "Need an account? Register" : "Already have an account? Sign in"}
                  </button>
                </div>
              )}
              {githubMFAPrompt && (
                <button type="button" onClick={() => { setGithubMFAPrompt(false); setMfaCodePrompt(false); setMfaCodeInput(""); setAuthError(null); }} className="w-full text-xs text-indigo-400 hover:underline">
                  Back to sign-in
                </button>
              )}
            </form>
          </div>
        </div>
      )}
    </div>
  );
}
