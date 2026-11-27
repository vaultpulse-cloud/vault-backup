import Link from "next/link";
import Logo from "@/components/Logo";

export const LEGAL_LAST_UPDATED = "2 October 2026";

export function LegalSection({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="space-y-3">
      <h2 className="text-xl font-semibold text-white">{title}</h2>
      <div className="space-y-3 text-sm leading-relaxed text-slate-300 [&_a]:text-indigo-400 [&_a:hover]:underline [&_ul]:list-disc [&_ul]:pl-6 [&_ul]:space-y-1.5 [&_strong]:text-slate-100">
        {children}
      </div>
    </section>
  );
}

export default function LegalPage({ title, intro, children }: { title: string; intro: string; children: React.ReactNode }) {
  return (
    <div className="min-h-screen bg-slate-950 text-slate-200 flex flex-col">
      <header className="border-b border-slate-900 px-6 py-4">
        <div className="max-w-4xl mx-auto flex items-center justify-between">
          <Link href="/" aria-label="Vault Backup home">
            <Logo variant="full" height={28} className="h-7 w-auto" />
          </Link>
          <Link href="/" className="text-xs font-semibold text-slate-400 hover:text-white transition">
            ← Back to home
          </Link>
        </div>
      </header>

      <main className="flex-1 px-6 py-14">
        <article className="max-w-4xl mx-auto space-y-10">
          <div className="space-y-3">
            <h1 className="text-3xl md:text-4xl font-bold text-white">{title}</h1>
            <p className="text-xs text-slate-500">Last updated: {LEGAL_LAST_UPDATED}</p>
            <p className="text-sm leading-relaxed text-slate-300">{intro}</p>
          </div>
          {children}
        </article>
      </main>

      <footer className="border-t border-slate-900 py-8 px-6">
        <div className="max-w-4xl mx-auto flex flex-col md:flex-row justify-between items-center gap-4 text-xs text-slate-500">
          <p>© {new Date().getFullYear()} Vault Backup Cloud Systems. All rights reserved.</p>
          <nav className="flex gap-5">
            <Link href="/privacy" className="hover:text-white transition">Privacy Policy</Link>
            <Link href="/terms" className="hover:text-white transition">Terms of Service</Link>
            <Link href="/#contact" className="hover:text-white transition">Contact</Link>
          </nav>
        </div>
      </footer>
    </div>
  );
}
