import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "Vault Backup",
  description: "Self-hosted GitHub repository backup to your own S3 or Azure Blob Storage.",
};

export default function RootLayout({ children }: LayoutProps<"/">) {
  return <html lang="en"><body className="min-h-full flex flex-col">{children}</body></html>;
}
