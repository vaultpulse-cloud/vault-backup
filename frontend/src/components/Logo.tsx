import React from "react";

export default function Logo({ className = "", variant = "full" }: {
  className?: string;
  variant?: "full" | "icon";
  height?: number | string;
  width?: number | string;
}) {
  return <span className={`font-bold tracking-tight ${className}`}>{variant === "icon" ? "VB" : "Vault Backup"}</span>;
}
