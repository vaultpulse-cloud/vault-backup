"use client";

import { useEffect } from "react";
import { useRouter } from "next/navigation";

// GitHub backups now live on the main dashboard. Keep this route so old links
// and in-flight GitHub App install callbacks still land in the right place.
export default function GitHubBackupsRedirect() {
  const router = useRouter();
  useEffect(() => {
    const installResult = new URLSearchParams(window.location.search).get("github_install");
    router.replace(installResult ? `/dashboard/?github_install=${encodeURIComponent(installResult)}` : "/dashboard/?tab=repositories");
  }, [router]);
  return null;
}
