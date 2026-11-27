import type { NextConfig } from "next";

const nextConfig: NextConfig = {
  // Serve the static export alongside the Go API.
  output: "export",
  // Emit directory-style URLs such as `/dashboard/index.html`.
  trailingSlash: true,
  images: {
    // No remote image optimization server exists in a static export; we
    // don't use next/image today, but this keeps it usable if we ever do.
    unoptimized: true,
  },
};

export default nextConfig;
