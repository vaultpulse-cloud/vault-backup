"use client";

import React, { useCallback, useEffect, useState } from "react";
import { AlertCircle, AlertTriangle, CheckCircle2, ExternalLink, GitBranch, LoaderCircle, PlugZap, RefreshCw, Save, Trash2, XCircle } from "lucide-react";
import S3RolePolicies from "@/components/S3RolePolicies";
import {
  buttonPrimary,
  buttonSecondary,
  errorMessage,
  githubAPI,
  planPausedMessage,
  storageLocation,
  storageProvider,
  type GitHubInstallation,
  type GitHubStorageDestination,
  type StorageProvider,
} from "./api";

type StorageAuthType = "role" | "access_keys" | "client_secret";
type StorageInput = {
  provider: StorageProvider;
  bucket: string;
  region: string;
  role_arn: string;
  prefix: string;
  auth_type: StorageAuthType;
  s3_auth_type: "role" | "access_keys";
  access_key_id: string;
  secret_access_key: string;
  azure_account: string;
  azure_container: string;
  azure_tenant_id: string;
  azure_client_id: string;
  azure_client_secret: string;
};
type TestResult = { state: "testing" | "ok" | "error"; message: string };

const storageFields = [
  ["bucket", "S3 bucket name", ""],
  ["region", "AWS region", "eu-west-2"],
  ["role_arn", "Cross-account IAM role ARN", "arn:aws:iam::123456789012:role/Vault BackupBackups"],
  ["prefix", "Object prefix", "vaultpulse"],
] as const;

/**
 * Organization-settings section for GitHub App connections and the
 * customer-owned archive destination each connection backs up to.
 */
export default function GitHubConnections({
  token,
  canManage,
  initialNotice,
  initialError,
}: {
  token: string;
  canManage: boolean;
  initialNotice?: string;
  initialError?: string;
}) {
  const [installations, setInstallations] = useState<GitHubInstallation[]>([]);
  const [destinations, setDestinations] = useState<Record<string, GitHubStorageDestination>>({});
  const [storageInputs, setStorageInputs] = useState<Record<string, StorageInput>>({});
  const [testResults, setTestResults] = useState<Record<string, TestResult>>({});
  const [loading, setLoading] = useState(true);
  const [startingInstall, setStartingInstall] = useState(false);
  const [savingID, setSavingID] = useState<string | null>(null);
  const [removingID, setRemovingID] = useState<string | null>(null);
  const [error, setError] = useState(initialError || "");
  const [notice, setNotice] = useState(initialNotice || "");

  const loadInstallations = useCallback(async () => {
    setLoading(true);
    setStorageInputs((current) => Object.fromEntries(
      Object.entries(current).map(([id, input]) => [id, { ...input, access_key_id: "", secret_access_key: "", azure_client_secret: "" }]),
    ));
    try {
      const list = (await githubAPI<GitHubInstallation[] | null>(token, "/github/installations", {}, "Could not load GitHub connections")) ?? [];
      setInstallations(list);
      const entries = await Promise.all(
        list.map(async (installation) => {
          try {
            const destination = await githubAPI<GitHubStorageDestination>(token, `/github/installations/${installation.id}/storage`, {}, "Could not load storage destination");
            return [installation.id, destination] as const;
          } catch (storageError) {
            setError(errorMessage(storageError, "Could not load storage destination"));
            return null;
          }
        }),
      );
      const loaded = Object.fromEntries(entries.filter((entry) => entry !== null));
      setDestinations(loaded);
      setStorageInputs(Object.fromEntries(Object.entries(loaded).map(([id, destination]) => [id, {
        provider: storageProvider(destination),
        bucket: destination.bucket || "",
        region: destination.region || "",
        role_arn: destination.role_arn || "",
        prefix: destination.prefix || "vaultpulse",
        auth_type: storageProvider(destination) === "azure" ? "client_secret" : destination.auth_type === "access_keys" ? "access_keys" : "role",
        s3_auth_type: destination.auth_type === "access_keys" ? "access_keys" : "role",
        access_key_id: "",
        secret_access_key: "",
        azure_account: destination.azure_account || "",
        azure_container: destination.azure_container || "",
        azure_tenant_id: destination.azure_tenant_id || "",
        azure_client_id: destination.azure_client_id || "",
        azure_client_secret: "",
      }])));
    } catch (loadError) {
      setError(errorMessage(loadError, "Could not load GitHub connections"));
    } finally {
      setLoading(false);
    }
  }, [token]);

  useEffect(() => {
    if (token) void loadInstallations();
  }, [token, loadInstallations]);

  const startInstallation = async () => {
    setStartingInstall(true);
    setError("");
    try {
      const data = await githubAPI<{ url: string }>(token, "/github/install", {}, "Could not start GitHub installation");
      window.location.assign(data.url);
    } catch (installError) {
      setError(errorMessage(installError, "Could not start GitHub installation"));
      setStartingInstall(false);
    }
  };

  const saveStorage = async (installationID: string) => {
    const input = storageInputs[installationID];
    const destination = destinations[installationID];
    if (!input || !destination) return;

    if (input.provider === "azure") {
      if (
        !input.azure_account.trim()
        || !input.azure_container.trim()
        || !input.azure_tenant_id.trim()
        || !input.azure_client_id.trim()
      ) {
        setError("Enter the Azure storage account, container, tenant ID, and client ID.");
        setNotice("");
        return;
      }
      const sameAzureIdentity = storageProvider(destination) === "azure"
        && input.azure_account.trim() === (destination.azure_account || "").trim()
        && input.azure_container.trim() === (destination.azure_container || "").trim()
        && input.azure_tenant_id.trim() === (destination.azure_tenant_id || "").trim()
        && input.azure_client_id.trim() === (destination.azure_client_id || "").trim();
      if (!input.azure_client_secret && !(sameAzureIdentity && destination.has_azure_client_secret)) {
        setError("Enter the Azure client secret value. A saved secret is kept only when the tenant, client, account, and container stay the same.");
        setNotice("");
        return;
      }
    } else if (input.auth_type === "access_keys") {
      const hasAccessKeyID = input.access_key_id.trim().length > 0;
      const hasSecretAccessKey = input.secret_access_key.length > 0;
      if (hasAccessKeyID !== hasSecretAccessKey) {
        setError("Enter both AWS access keys to save or rotate credentials.");
        setNotice("");
        return;
      }
      const hasSavedKeys = destination.auth_type === "access_keys" && destination.has_access_keys;
      if (!hasAccessKeyID && !hasSavedKeys) {
        setError("Enter both long-lived AWS access keys for a dedicated IAM user. Temporary credentials are not supported. Do not use root-account keys.");
        setNotice("");
        return;
      }
    }

    setSavingID(installationID);
    setError("");
    setNotice("");
    try {
      const requestBody = input.provider === "azure"
        ? {
            provider: "azure",
            auth_type: "client_secret",
            azure_account: input.azure_account.trim(),
            azure_container: input.azure_container.trim(),
            azure_tenant_id: input.azure_tenant_id.trim(),
            azure_client_id: input.azure_client_id.trim(),
            ...(input.azure_client_secret ? { azure_client_secret: input.azure_client_secret } : {}),
            prefix: input.prefix.trim(),
          }
        : input.auth_type === "role"
          ? {
              provider: "s3",
              bucket: input.bucket,
              region: input.region,
              role_arn: input.role_arn,
              prefix: input.prefix,
              auth_type: input.auth_type,
            }
          : {
              provider: "s3",
              bucket: input.bucket,
              region: input.region,
              prefix: input.prefix,
              auth_type: input.auth_type,
              access_key_id: input.access_key_id,
              secret_access_key: input.secret_access_key,
            };
      const data = await githubAPI<GitHubStorageDestination>(token, `/github/installations/${installationID}/storage`, {
        method: "PUT",
        body: JSON.stringify(requestBody),
      }, "Could not save storage destination");
      const savedAuthType = input.provider === "azure" ? "client_secret" : data.auth_type ?? input.auth_type;
      setDestinations((current) => ({
        ...current,
        [installationID]: {
          ...data,
          provider: data.provider ?? input.provider,
          auth_type: savedAuthType,
          has_azure_client_secret: data.has_azure_client_secret ?? (
            input.provider === "azure" && (Boolean(input.azure_client_secret) || current[installationID]?.has_azure_client_secret)
          ),
          has_access_keys: data.has_access_keys ?? (
            savedAuthType === "access_keys" &&
            (Boolean(input.access_key_id && input.secret_access_key) || current[installationID]?.has_access_keys)
          ),
          trusted_principal_arn: data.trusted_principal_arn || current[installationID]?.trusted_principal_arn,
        },
      }));
      setStorageInputs((current) => ({
        ...current,
        [installationID]: { ...current[installationID], access_key_id: "", secret_access_key: "", azure_client_secret: "" },
      }));
      setTestResults((current) => {
        const next = { ...current };
        delete next[installationID];
        return next;
      });
      setNotice(`${input.provider === "azure" ? "Azure Blob" : "S3"} destination validated and saved. Selected repositories will now be backed up daily.`);
    } catch (storageError) {
      setError(errorMessage(storageError, "Could not save storage destination"));
    } finally {
      setStorageInputs((current) => ({
        ...current,
        [installationID]: current[installationID]
          ? { ...current[installationID], azure_client_secret: "" }
          : current[installationID],
      }));
      setSavingID(null);
    }
  };

  const testStorage = async (installationID: string) => {
    setTestResults((current) => ({ ...current, [installationID]: { state: "testing", message: "Testing connection..." } }));
    try {
      const data = await githubAPI<{ message?: string }>(token, `/github/installations/${installationID}/storage/test`, { method: "POST" }, "Storage connection test failed");
      setTestResults((current) => ({ ...current, [installationID]: { state: "ok", message: data.message || "Connection successful" } }));
    } catch (storageError) {
      setTestResults((current) => ({ ...current, [installationID]: { state: "error", message: errorMessage(storageError, "Storage connection test failed") } }));
    }
  };

  const removeInstallation = async (installation: GitHubInstallation) => {
    const confirmed = window.confirm(
      `Remove the GitHub connection for ${installation.account_login}?\n\n` +
        "This uninstalls the Vault Backup App from the GitHub account and deletes its repository selection, storage settings and run history in Vault Backup. " +
        "Backups already stored in your archive destination are not deleted.",
    );
    if (!confirmed) return;
    setRemovingID(installation.id);
    setError("");
    setNotice("");
    try {
      const data = await githubAPI<{ message: string }>(token, `/github/installations/${installation.id}`, { method: "DELETE" }, "Could not remove GitHub connection");
      const forget = <T,>(record: Record<string, T>) => {
        const next = { ...record };
        delete next[installation.id];
        return next;
      };
      // Removing a connection can free plan capacity and resume a paused one.
      void loadInstallations();
      setDestinations(forget);
      setStorageInputs(forget);
      setTestResults(forget);
      setNotice(data.message);
    } catch (removeError) {
      setError(errorMessage(removeError, "Could not remove GitHub connection"));
    } finally {
      setRemovingID(null);
    }
  };

  const updateInput = (installationID: string, key: Exclude<keyof StorageInput, "auth_type" | "s3_auth_type" | "provider">, value: string) =>
    setStorageInputs((current) => ({
      ...current,
      [installationID]: {
        provider: current[installationID]?.provider || "s3",
        bucket: current[installationID]?.bucket || "",
        region: current[installationID]?.region || "",
        role_arn: current[installationID]?.role_arn || "",
        prefix: current[installationID]?.prefix ?? "vaultpulse",
        auth_type: current[installationID]?.auth_type ?? "role",
        s3_auth_type: current[installationID]?.s3_auth_type ?? "role",
        access_key_id: current[installationID]?.access_key_id || "",
        secret_access_key: current[installationID]?.secret_access_key || "",
        azure_account: current[installationID]?.azure_account || "",
        azure_container: current[installationID]?.azure_container || "",
        azure_tenant_id: current[installationID]?.azure_tenant_id || "",
        azure_client_id: current[installationID]?.azure_client_id || "",
        azure_client_secret: current[installationID]?.azure_client_secret || "",
        [key]: value,
      },
    }));

  const updateProvider = (installationID: string, provider: StorageProvider) =>
    setStorageInputs((current) => {
      const input = current[installationID];
      if (!input) return current;
      return {
        ...current,
        [installationID]: {
          ...input,
          provider,
          auth_type: provider === "azure" ? "client_secret" : input.s3_auth_type,
          access_key_id: "",
          secret_access_key: "",
          azure_client_secret: "",
        },
      };
    });

  const updateAuthType = (installationID: string, auth_type: StorageAuthType) =>
    setStorageInputs((current) => {
      const input = current[installationID];
      if (!input) return current;
      return {
        ...current,
        [installationID]: {
          ...input,
          auth_type,
          s3_auth_type: auth_type === "access_keys" ? "access_keys" : "role",
          access_key_id: "",
          secret_access_key: "",
        },
      };
    });

  return (
    <section className="space-y-4 rounded-xl border border-slate-800 bg-slate-900/40 p-6">
      <div className="flex flex-col justify-between gap-4 sm:flex-row sm:items-start">
        <div>
          <div className="flex items-center gap-2">
            <GitBranch className="h-4 w-4 text-sky-400" />
            <h3 className="text-base font-semibold text-white">GitHub connections &amp; backup storage</h3>
          </div>
          <p className="mt-1 max-w-2xl text-xs leading-relaxed text-slate-400">
            Install the Vault Backup GitHub App on any GitHub organization or personal account, then choose a private S3 bucket or Azure Blob container you own.
            Repository snapshots are written straight to that destination. Vault Backup never keeps a copy.
          </p>
        </div>
        <div className="flex shrink-0 gap-2">
          <button onClick={() => void loadInstallations()} disabled={loading || savingID !== null || removingID !== null} className={buttonSecondary} title="Refresh connections">
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? "animate-spin" : ""}`} />
          </button>
          {canManage && (
            <button
              onClick={() => void startInstallation()}
              disabled={startingInstall}
              className="inline-flex cursor-pointer items-center gap-2 rounded-lg bg-gradient-to-r from-indigo-600 to-sky-600 px-3.5 py-2 text-xs font-semibold text-white shadow-md shadow-indigo-600/20 transition hover:from-indigo-500 hover:to-sky-500 active:scale-[0.98] disabled:cursor-not-allowed disabled:opacity-50"
            >
              {startingInstall ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <ExternalLink className="h-3.5 w-3.5" />}
              Connect GitHub account
            </button>
          )}
        </div>
      </div>

      {(error || notice) && (
        <div className={`flex items-start gap-2 rounded-lg border p-3 text-xs ${
          error ? "border-rose-500/30 bg-rose-500/10 text-rose-300" : "border-emerald-500/30 bg-emerald-500/10 text-emerald-300"
        }`}>
          {error ? <AlertCircle className="mt-0.5 h-3.5 w-3.5 shrink-0" /> : <CheckCircle2 className="mt-0.5 h-3.5 w-3.5 shrink-0" />}
          <span>{error || notice}</span>
        </div>
      )}

      {loading && installations.length === 0 ? (
        <div className="flex items-center justify-center gap-2 p-8 text-xs text-slate-400">
          <LoaderCircle className="h-4 w-4 animate-spin" /> Loading GitHub connections...
        </div>
      ) : installations.length === 0 ? (
        <div className="rounded-lg border border-dashed border-slate-700 p-8 text-center">
          <GitBranch className="mx-auto h-7 w-7 text-slate-600" />
          <p className="mt-2 text-sm font-medium text-slate-300">No GitHub accounts connected</p>
          <p className="mt-1 text-xs text-slate-500">
            {canManage ? "Use Connect GitHub account to install the Vault Backup App." : "Ask an organization owner or admin to connect GitHub."}
          </p>
        </div>
      ) : (
        installations.map((installation) => {
          const destination = destinations[installation.id];
          const input = storageInputs[installation.id];
          const testResult = testResults[installation.id];
          const paused = Boolean(installation.plan_paused);
          const editable = canManage && installation.status === "active" && !paused;
          const saving = savingID === installation.id;
          const inputDisabled = !editable || savingID !== null || removingID === installation.id;
          const provider = input?.provider ?? storageProvider(destination);
          const authType = input?.auth_type ?? (provider === "azure" ? "client_secret" : "role");
          return (
            <article key={installation.id} className="overflow-hidden rounded-lg border border-slate-800 bg-slate-950/40">
              <div className="flex flex-wrap items-center justify-between gap-3 border-b border-slate-800 px-4 py-3">
                <div>
                  <div className="flex items-center gap-2">
                    <span className="font-semibold text-white">{installation.account_login}</span>
                    <span className={`rounded-full px-2 py-0.5 text-[10px] font-semibold uppercase ${
                      installation.status === "active" ? "bg-emerald-500/10 text-emerald-400" : "bg-amber-500/10 text-amber-300"
                    }`}>
                      {installation.status}
                    </span>
                    {paused && (
                      <span className="rounded-full bg-fuchsia-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase text-fuchsia-300">Unavailable</span>
                    )}
                    {destination?.configured ? (
                      <span className="rounded-full bg-sky-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase text-sky-300">Storage ready</span>
                    ) : (
                      <span className="rounded-full bg-amber-500/10 px-2 py-0.5 text-[10px] font-semibold uppercase text-amber-300">Storage needed</span>
                    )}
                  </div>
                  <p className="mt-0.5 text-[11px] text-slate-500">
                    {installation.account_type} · Installation {installation.installation_id}
                    {destination?.configured ? ` · ${storageLocation(destination)}` : ""}
                  </p>
                </div>
                {canManage && (
                  <button
                    onClick={() => void removeInstallation(installation)}
                    disabled={removingID === installation.id || saving}
                    className="inline-flex cursor-pointer items-center gap-2 rounded-lg border border-red-500/40 bg-red-500/10 px-3 py-2 text-xs font-medium text-red-300 shadow-sm transition hover:border-red-400 hover:bg-red-500/20 hover:text-red-200 disabled:cursor-not-allowed disabled:opacity-50"
                  >
                    {removingID === installation.id ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                    Remove
                  </button>
                )}
              </div>

              {paused && (
                <div className="flex flex-wrap items-center justify-between gap-2 border-b border-slate-800 bg-fuchsia-500/5 px-4 py-2.5 text-xs text-fuchsia-200">
                  <span className="flex items-center gap-2"><AlertTriangle className="h-3.5 w-3.5 shrink-0" /> {planPausedMessage}</span>
                </div>
              )}
              <div className="p-4">
                <p className="text-xs font-semibold text-slate-200">Customer-owned archive storage</p>
                <p className="mt-0.5 text-[11px] text-slate-500">Daily snapshots · {destination?.retention_days || 30}-day retention</p>
                <label className="mt-3 block max-w-md text-xs text-slate-400">
                  Storage provider
                  <select
                    value={provider}
                    onChange={(event) => updateProvider(installation.id, event.target.value as StorageProvider)}
                    disabled={inputDisabled}
                    className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                  >
                    <option value="s3">Amazon S3</option>
                    <option value="azure">Azure Blob Storage</option>
                  </select>
                </label>
                <div className="mt-3 rounded-lg border border-amber-500/20 bg-amber-500/5 p-3 text-[11px] leading-relaxed text-amber-200">
                  Changing the provider, bucket, region, account, container, or prefix changes the archive location; it does not migrate existing snapshots/history. The backend rejects location changes if any completed archive or pending/running backup exists. You can rotate credentials without changing the location.
                </div>
                {provider === "s3" ? (
                  <>
                <label className="mt-3 block max-w-md text-xs text-slate-400">
                  AWS authentication
                  <select
                    value={authType}
                    onChange={(event) => updateAuthType(installation.id, event.target.value as StorageAuthType)}
                    disabled={inputDisabled}
                    className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                  >
                    <option value="role">IAM role (recommended)</option>
                    <option value="access_keys">IAM access keys</option>
                  </select>
                </label>
                {authType === "access_keys" && (
                  <>
                    <p className="mt-2 max-w-3xl text-[11px] leading-relaxed text-slate-400">
                      Use long-lived access keys for a dedicated IAM user with only the permissions shown below. Temporary credentials are not supported.
                      Never use your AWS root account or root access keys.
                      {" "}Saved credentials are never returned by the API.
                      {destination?.auth_type === "access_keys" && destination.has_access_keys
                        ? " Leave both fields blank to keep the saved credentials, or enter both to rotate them."
                        : " Enter both keys; these fields clear after saving or refreshing."}
                    </p>
                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
                      <label className="block text-xs text-slate-400">
                        AWS access key ID
                        <input
                          type="password"
                          autoComplete="off"
                          value={input?.access_key_id || ""}
                          onChange={(event) => updateInput(installation.id, "access_key_id", event.target.value)}
                          disabled={inputDisabled}
                          className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                        />
                      </label>
                      <label className="block text-xs text-slate-400">
                        AWS secret access key
                        <input
                          type="password"
                          autoComplete="off"
                          value={input?.secret_access_key || ""}
                          onChange={(event) => updateInput(installation.id, "secret_access_key", event.target.value)}
                          disabled={inputDisabled}
                          className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                        />
                      </label>
                    </div>
                  </>
                )}
                <div className="mt-3 grid gap-3 sm:grid-cols-2">
                  {storageFields.filter(([key]) => key !== "role_arn" || authType === "role").map(([key, label, placeholder]) => (
                    <label key={key} className="block text-xs text-slate-400">
                      {label}
                      <input
                        value={input?.[key] || ""}
                        onChange={(event) => updateInput(installation.id, key, event.target.value)}
                        placeholder={placeholder}
                        disabled={inputDisabled}
                        className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                      />
                    </label>
                  ))}
                </div>
                  </>
                ) : (
                  <>
                    <div className="mt-3 grid gap-3 sm:grid-cols-2">
                      {([
                        ["azure_account", "Storage account name", "mystorageaccount"],
                        ["azure_container", "Private container name", "github-archives"],
                        ["azure_tenant_id", "Microsoft Entra tenant ID", "Tenant (directory) ID"],
                        ["azure_client_id", "Microsoft Entra application client ID", "Application (client) ID"],
                      ] as const).map(([key, label, placeholder]) => (
                        <label key={key} className="block text-xs text-slate-400">
                          {label}
                          <input
                            value={input?.[key] || ""}
                            onChange={(event) => updateInput(installation.id, key, event.target.value)}
                            placeholder={placeholder}
                            disabled={inputDisabled}
                            className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                          />
                        </label>
                      ))}
                      <label className="block text-xs text-slate-400">
                        Client secret value
                        <input
                          type="password"
                          autoComplete="new-password"
                          value={input?.azure_client_secret || ""}
                          onChange={(event) => updateInput(installation.id, "azure_client_secret", event.target.value)}
                          disabled={inputDisabled}
                          className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                        />
                        <span className="mt-1 block text-[11px] text-slate-500">
                          {destination?.has_azure_client_secret && storageProvider(destination) === "azure"
                            ? "A saved secret is stored. Leave this blank to keep it only if tenant, client, account, and container are unchanged."
                            : "Enter the secret VALUE (not its secret ID). It is never returned and this field clears after saving or refreshing."}
                        </span>
                      </label>
                      <label className="block text-xs text-slate-400">
                        Blob name prefix
                        <input
                          value={input?.prefix || ""}
                          onChange={(event) => updateInput(installation.id, "prefix", event.target.value)}
                          placeholder="vaultpulse"
                          disabled={inputDisabled}
                          className="mt-1.5 w-full rounded-lg border border-slate-700 bg-slate-950 px-3 py-2 text-sm text-white outline-none focus:border-indigo-500 disabled:opacity-60"
                        />
                      </label>
                    </div>
                    <div className="mt-3 space-y-2 rounded-lg border border-sky-500/20 bg-sky-500/5 p-3 text-[11px] leading-relaxed text-slate-300">
                      <p className="font-semibold text-sky-200">Azure setup (Azure public cloud)</p>
                      <p>Create or use an Entra application with a service principal. Grant it <strong>Storage Blob Data Contributor</strong> scoped to the existing private container. Enter the tenant ID, application client ID, and the client secret VALUE. The storage account field is its account name, not a URL.</p>
                      <p>Keep the secret valid and rotate it before expiry. The Vault Backup backend must be able to reach the account&apos;s public Blob endpoint; storage networking rules that block it will prevent backups and restores.</p>
                      <p>Snapshot/version cleanup needs Delete permission. Azure soft-delete, immutable/locked copies, and retention policies can keep deleted data beyond Vault Backup&apos;s retention period.</p>
                    </div>
                  </>
                )}
                {editable && (
                  <>
                    {provider === "s3" && <S3RolePolicies
                        bucket={input?.bucket || ""}
                        prefix={input?.prefix || "vaultpulse"}
                        externalID={destination?.external_id || ""}
                        principalARN={destination?.trusted_principal_arn || ""}
                        includeTrust={authType === "role"}
                      />}
                    <div className="mt-3 flex flex-wrap items-center gap-2">
                      <button
                        onClick={() => void saveStorage(installation.id)}
                        disabled={savingID !== null || removingID !== null || !destination || saving}
                        className={buttonPrimary}
                      >
                        {savingID === installation.id ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" />}
                        Save and validate
                      </button>
                      <button
                        onClick={() => void testStorage(installation.id)}
                        disabled={!destination?.configured || testResult?.state === "testing" || saving || removingID === installation.id}
                        title={destination?.configured ? undefined : "Save and validate the storage destination first"}
                        className={buttonSecondary}
                      >
                        {testResult?.state === "testing" ? <LoaderCircle className="h-3.5 w-3.5 animate-spin" /> : <PlugZap className="h-3.5 w-3.5" />}
                        Test connection
                      </button>
                      {testResult && (
                        <span
                          role="status"
                          className={`inline-flex items-center gap-1.5 text-xs ${
                            testResult.state === "ok" ? "text-emerald-400" : testResult.state === "error" ? "text-red-400" : "text-slate-400"
                          }`}
                        >
                          {testResult.state === "ok" && <CheckCircle2 className="h-3.5 w-3.5 shrink-0" />}
                          {testResult.state === "error" && <XCircle className="h-3.5 w-3.5 shrink-0" />}
                          {testResult.message}
                        </span>
                      )}
                    </div>
                  </>
                )}
              </div>
            </article>
          );
        })
      )}
    </section>
  );
}
