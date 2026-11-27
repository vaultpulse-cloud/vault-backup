import type { MetadataRoute } from "next";

// Required for `output: "export"` (static export) - see next.config.ts.
export const dynamic = "force-static";

export default function robots(): MetadataRoute.Robots {
  return {
    rules: [
      {
        userAgent: "*",
        allow: "/",
        disallow: ["/dashboard", "/superadmin", "/api/"],
      },
    ],
  };
}
