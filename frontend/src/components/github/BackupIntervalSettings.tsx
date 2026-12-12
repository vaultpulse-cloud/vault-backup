"use client";

import { useState } from "react";
import { buttonSecondary, errorMessage, githubAPI } from "./api";

export default function BackupIntervalSettings({
  token, path, initialInterval, workspaceInterval, canManage, onSaved, label,
}: {
  token: string;
  path: string;
  initialInterval: string;
  workspaceInterval?: string;
  canManage: boolean;
  onSaved: (interval: string) => void;
  label: string;
}) {
  const [value, setValue] = useState(initialInterval);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  return (
    <form className="flex flex-wrap items-center gap-2 text-xs" onSubmit={async (event) => {
      event.preventDefault();
      setBusy(true);
      setError("");
      setNotice("");
      try {
        await githubAPI(token, path, { method: "PUT", body: JSON.stringify({ backup_interval: value }) }, "Could not save backup interval");
        setNotice("Saved");
        onSaved(value);
      } catch (err) {
        setError(errorMessage(err, "Could not save backup interval"));
      } finally {
        setBusy(false);
      }
    }}>
      <label className="flex items-center gap-2 text-slate-400">
        {label}
        <input
          aria-label={label}
          value={value}
          onChange={(event) => setValue(event.target.value)}
          disabled={!canManage || busy}
          placeholder={workspaceInterval ? `Inherit ${workspaceInterval}` : "1d"}
          required={!workspaceInterval}
          pattern="[1-9][0-9]*[dhm]"
          maxLength={32}
          className="w-28 rounded border border-slate-700 bg-slate-950 px-2 py-1.5 text-slate-200"
        />
      </label>
      {canManage && <button type="submit" disabled={busy} className={buttonSecondary}>{busy ? "Saving..." : "Save"}</button>}
      {workspaceInterval && <span className="text-slate-500">Blank uses workspace: {workspaceInterval}</span>}
      {error && <span role="alert" className="text-rose-400">{error}</span>}
      {notice && <span role="status" className="text-emerald-400">{notice}</span>}
    </form>
  );
}
