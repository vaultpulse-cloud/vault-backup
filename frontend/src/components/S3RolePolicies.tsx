"use client";

import React, { useState } from "react";
import { Check, ChevronDown, Copy, FileJson } from "lucide-react";

interface S3RolePoliciesProps {
  bucket: string;
  prefix: string;
  externalID: string;
  principalARN: string;
  includeTrust?: boolean;
  // Expanded until the user toggles it; typically true while storage is unconfigured.
  defaultOpen?: boolean;
}

function partitionOf(principalARN: string): string {
  const match = /^arn:([^:]+):/.exec(principalARN);
  return match ? match[1] : "aws";
}

export function buildTrustPolicy(principalARN: string, externalID: string): string {
  return JSON.stringify(
    {
      Version: "2012-10-17",
      Statement: [
        {
          Effect: "Allow",
          Principal: { AWS: principalARN || "VAULTPULSE_PRINCIPAL_ARN" },
          Action: "sts:AssumeRole",
          Condition: { StringEquals: { "sts:ExternalId": externalID || "EXTERNAL_ID" } },
        },
      ],
    },
    null,
    2,
  );
}

export function buildPermissionsPolicy(principalARN: string, bucket: string, prefix: string): string {
  const partition = partitionOf(principalARN);
  const bucketName = bucket.trim() || "YOUR_BUCKET_NAME";
  const objectPrefix = `${prefix.trim().replace(/^\/+|\/+$/g, "") || "vaultpulse"}/github/*`;
  return JSON.stringify(
    {
      Version: "2012-10-17",
      Statement: [
        {
          Effect: "Allow",
          Action: ["s3:ListBucketVersions"],
          Resource: `arn:${partition}:s3:::${bucketName}`,
          Condition: { StringLike: { "s3:prefix": [objectPrefix] } },
        },
        {
          Effect: "Allow",
          Action: [
            "s3:GetObject",
            "s3:PutObject",
            "s3:DeleteObject",
            "s3:DeleteObjectVersion",
            "s3:AbortMultipartUpload",
            "s3:ListMultipartUploadParts",
          ],
          Resource: `arn:${partition}:s3:::${bucketName}/${objectPrefix}`,
        },
      ],
    },
    null,
    2,
  );
}

function PolicyBlock({ title, description, policy }: { title: string; description: string; policy: string }) {
  const [copied, setCopied] = useState(false);
  const [failed, setFailed] = useState(false);

  const copy = async () => {
    try {
      await navigator.clipboard.writeText(policy);
      setFailed(false);
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    } catch {
      setFailed(true);
    }
  };

  return (
    <div className="rounded-lg border border-slate-800 bg-slate-950">
      <div className="flex items-start justify-between gap-3 border-b border-slate-800 px-3 py-2">
        <div>
          <p className="text-xs font-semibold text-white">{title}</p>
          <p className="mt-0.5 text-[11px] text-slate-500">{description}</p>
        </div>
        <button
          type="button"
          onClick={() => void copy()}
          className="inline-flex shrink-0 cursor-pointer items-center gap-1.5 rounded-md border border-slate-700 px-2 py-1 text-[11px] font-medium text-slate-300 transition hover:border-slate-600 hover:text-white"
        >
          {copied ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
          {copied ? "Copied" : failed ? "Copy failed" : "Copy"}
        </button>
      </div>
      <pre className="max-h-64 overflow-auto p-3 text-[11px] leading-relaxed text-slate-300">
        <code>{policy}</code>
      </pre>
    </div>
  );
}

export default function S3RolePolicies({
  bucket,
  prefix,
  externalID,
  principalARN,
  includeTrust = true,
  defaultOpen = false,
}: S3RolePoliciesProps) {
  // null = follow defaultOpen, which can change once the destination loads.
  const [userOpen, setUserOpen] = useState<boolean | null>(null);
  const open = userOpen ?? defaultOpen;
  const title = includeTrust ? "IAM role setup: trust and permissions policies" : "IAM permissions policy";

  return (
    <div className="mt-4 rounded-lg border border-slate-800 bg-slate-950/40">
      <button
        type="button"
        onClick={() => setUserOpen(!open)}
        aria-expanded={open}
        className="flex w-full cursor-pointer items-center justify-between gap-3 rounded-lg px-3 py-2.5 text-left transition hover:bg-slate-800/40"
      >
        <span className="inline-flex items-center gap-2 text-xs font-semibold text-slate-200">
          <FileJson className="h-3.5 w-3.5 text-indigo-400" />
          {title}
        </span>
        <span className="inline-flex items-center gap-1 text-[11px] text-slate-500">
          {open ? "Hide" : "Show"}
          <ChevronDown className={`h-3.5 w-3.5 transition-transform ${open ? "rotate-180" : ""}`} />
        </span>
      </button>
      {open && (
        <div className="space-y-3 border-t border-slate-800 p-3">
          {includeTrust ? (
            <>
              <p className="text-[11px] leading-relaxed text-slate-500">
                In your AWS account, create an IAM role with the trust policy below, attach the permissions policy, then paste the role ARN above.
                The policies update as you edit the bucket name and prefix.
              </p>
              {!principalARN && (
                <p className="text-[11px] text-amber-300">
                  Vault Backup could not determine its AWS identity. Replace VAULTPULSE_PRINCIPAL_ARN with the Vault Backup backend role ARN.
                </p>
              )}
              <PolicyBlock
                title="Trust policy"
                description="IAM → Roles → Create role → Custom trust policy"
                policy={buildTrustPolicy(principalARN, externalID)}
              />
            </>
          ) : (
            <p className="text-[11px] leading-relaxed text-slate-500">
              Create a dedicated IAM user for Vault Backup, create long-lived access keys for it, and attach this permissions policy to that user.
              Temporary credentials are not supported. Do not use root credentials or root access keys.
            </p>
          )}
          <PolicyBlock
            title="Permissions policy"
            description={includeTrust ? "Attach to the role as an inline or customer-managed policy" : "Attach to the dedicated IAM user as an inline or customer-managed policy"}
            policy={buildPermissionsPolicy(principalARN, bucket, prefix)}
          />
        </div>
      )}
    </div>
  );
}
