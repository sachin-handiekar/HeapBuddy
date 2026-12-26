import { useState } from "react";
import { createFileRoute, Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { ArrowLeftRight, Search } from "lucide-react";
import { Header } from "@/components/landing/Header";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { api, formatBytes, formatBytesChange, formatDateTime, formatNumber } from "@/lib/api";
import type { ClassGrowth, Comparison, HeapReportSummary, OwnerGrowth } from "@/lib/mockData";

export const Route = createFileRoute("/compare/$base/$current")({
  head: () => ({ meta: [{ title: "Compare heap dumps — HeapBuddy" }] }),
  component: ComparePage,
});

const OWNERS_SHOWN = 15;

function ComparePage() {
  const { base, current } = Route.useParams();
  const { data, error } = useQuery({
    queryKey: ["compare", base, current],
    queryFn: () => api.getComparison(base, current),
    staleTime: 60_000,
  });

  return (
    <div className="min-h-screen bg-background text-foreground">
      <Header />
      <main className="mx-auto max-w-6xl space-y-8 px-4 py-8 sm:px-6 sm:py-10">
        <div className="flex items-start justify-between gap-4">
          <div>
            <h1 className="text-xl font-semibold tracking-tight sm:text-2xl">What grew</h1>
            <p className="mt-1 text-sm text-muted-foreground">
              Live objects only: garbage that was not collected yet is left out of both dumps.
            </p>
          </div>
          <Button asChild variant="outline" size="sm" className="gap-1.5">
            <Link to="/compare/$base/$current" params={{ base: current, current: base }}>
              <ArrowLeftRight className="h-3.5 w-3.5" />
              Swap
            </Link>
          </Button>
        </div>

        {error ? (
          <Alert variant="destructive">
            <AlertTitle>Couldn't compare the dumps</AlertTitle>
            <AlertDescription>{error.message}</AlertDescription>
          </Alert>
        ) : data ? (
          <Result data={data} />
        ) : (
          <Skeleton className="h-96 w-full rounded-xl" />
        )}
      </main>
    </div>
  );
}

function Result({ data }: { data: Comparison }) {
  const [allOwners, setAllOwners] = useState(false);
  const owners = allOwners ? data.owners : data.owners.slice(0, OWNERS_SHOWN);
  return (
    <>
      {data.notes.length > 0 && (
        <Alert>
          <AlertTitle>Read this with care</AlertTitle>
          <AlertDescription>
            {data.notes.map((n) => (
              <p key={n}>{n}</p>
            ))}
          </AlertDescription>
        </Alert>
      )}

      <div className="grid gap-3 sm:grid-cols-3">
        <DumpCard
          label="Before"
          dump={data.base}
          bytes={data.baseBytes}
          objects={data.baseObjects}
        />
        <DumpCard
          label="After"
          dump={data.current}
          bytes={data.currentBytes}
          objects={data.currentObjects}
        />
        <div className="rounded-xl border border-border bg-card p-4">
          <div className="text-xs text-muted-foreground">Change in live heap</div>
          <div className="mt-1 text-2xl font-semibold">
            {formatBytesChange(data.baseBytes, data.currentBytes)}
          </div>
          <div className="mt-1 text-xs text-muted-foreground">
            {formatCountChange(data.baseObjects, data.currentObjects)} objects
          </div>
        </div>
      </div>

      <section>
        <h2 className="font-semibold">What holds the growth</h2>
        <p className="mb-3 mt-1 text-sm text-muted-foreground">
          Every live object is counted once, under what alone keeps it in memory. Below each owner
          is the way down to where most of its growth is.
        </p>
        {owners.length === 0 ? (
          <p className="text-sm text-muted-foreground">Nothing changed.</p>
        ) : (
          <div className="overflow-x-auto rounded-xl border border-border bg-card">
            <table className="w-full text-sm">
              <Head columns={["Held by", "Count", "Before", "After", "Change"]} />
              <tbody>
                {owners.map((o) => (
                  <OwnerRow key={`${o.isClass} ${o.className}`} owner={o} />
                ))}
              </tbody>
            </table>
          </div>
        )}
        <Footer shown={owners.length} total={data.totalOwners} what="owners">
          {data.owners.length > owners.length && (
            <Button
              variant="link"
              className="h-auto p-0 text-xs"
              onClick={() => setAllOwners(true)}
            >
              Show more
            </Button>
          )}
        </Footer>
      </section>

      <Classes rows={data.classes} total={data.totalClasses} />
    </>
  );
}

function DumpCard({
  label,
  dump,
  bytes,
  objects,
}: {
  label: string;
  dump: HeapReportSummary;
  bytes: number;
  objects: number;
}) {
  return (
    <div className="min-w-0 rounded-xl border border-border bg-card p-4">
      <div className="text-xs text-muted-foreground">
        {label} · {formatDateTime(dump.createdAt)}
      </div>
      <div className="mt-1 text-2xl font-semibold">{formatBytes(bytes)}</div>
      <div className="mt-1 text-xs text-muted-foreground">{formatNumber(objects)} objects</div>
      <Link
        to="/report/$id"
        params={{ id: dump.id }}
        className="mt-2 block truncate font-mono text-xs text-[color:var(--accent-violet)] hover:underline"
      >
        {dump.filename}
      </Link>
    </div>
  );
}

function OwnerRow({ owner }: { owner: OwnerGrowth }) {
  const rows = [owner, ...owner.path];
  return rows.map((s, depth) => (
    <tr
      key={depth}
      className={depth === rows.length - 1 ? "border-b border-border last:border-b-0" : ""}
    >
      <td className="px-4 py-1.5 font-mono text-xs" style={{ paddingLeft: 16 + depth * 14 }}>
        {s.isClass && <span className="text-muted-foreground">static fields of </span>}
        <span className={depth === 0 ? "font-semibold" : "text-muted-foreground"}>
          {s.className}
        </span>
      </td>
      <Cell>{formatCounts(s.baseCount, s.currentCount)}</Cell>
      <Cell>{formatBytes(s.baseBytes)}</Cell>
      <Cell>{formatBytes(s.currentBytes)}</Cell>
      <Change from={s.baseBytes} to={s.currentBytes} />
    </tr>
  ));
}

function Classes({ rows, total }: { rows: ClassGrowth[]; total: number }) {
  const [query, setQuery] = useState("");
  const q = query.trim().toLowerCase();
  const shown = q ? rows.filter((r) => r.className.toLowerCase().includes(q)) : rows;
  return (
    <section>
      <div className="mb-3 flex flex-col gap-3 sm:flex-row sm:items-end sm:justify-between">
        <div>
          <h2 className="font-semibold">Classes that changed</h2>
          <p className="mt-1 text-sm text-muted-foreground">
            By the size of the instances themselves, without what they refer to.
          </p>
        </div>
        <div className="relative w-full sm:w-72">
          <Search className="pointer-events-none absolute left-3 top-1/2 h-3.5 w-3.5 -translate-y-1/2 text-muted-foreground" />
          <Input
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            placeholder="Filter by class name…"
            aria-label="Filter by class name"
            className="h-9 pl-9 font-mono text-xs"
          />
        </div>
      </div>
      {shown.length === 0 ? (
        <p className="text-sm text-muted-foreground">
          {q ? `No classes match “${query}”.` : "Nothing changed."}
        </p>
      ) : (
        <div className="max-h-[640px] overflow-auto rounded-xl border border-border bg-card">
          <table className="w-full text-sm">
            <Head columns={["Class", "Instances", "Before", "After", "Change"]} />
            <tbody>
              {shown.map((r) => (
                <tr key={r.className} className="border-b border-border last:border-b-0">
                  <td className="px-4 py-1.5 font-mono text-xs">{r.className}</td>
                  <Cell>{formatCounts(r.baseInstances, r.currentInstances)}</Cell>
                  <Cell>{formatBytes(r.baseBytes)}</Cell>
                  <Cell>{formatBytes(r.currentBytes)}</Cell>
                  <Change from={r.baseBytes} to={r.currentBytes} />
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <Footer shown={shown.length} total={total} what="classes" />
    </section>
  );
}

function Head({ columns }: { columns: string[] }) {
  return (
    <thead className="sticky top-0 border-b border-border bg-card text-left text-xs text-muted-foreground">
      <tr>
        {columns.map((c, i) => (
          <th key={c} className={`px-4 py-2 font-medium ${i > 0 ? "text-right" : ""}`}>
            {c}
          </th>
        ))}
      </tr>
    </thead>
  );
}

function Cell({ children }: { children: React.ReactNode }) {
  return (
    <td className="whitespace-nowrap px-4 py-1.5 text-right font-mono text-xs tabular-nums text-muted-foreground">
      {children}
    </td>
  );
}

function Change({ from, to }: { from: number; to: number }) {
  const color = to > from ? "text-destructive" : to < from ? "text-success" : "";
  return (
    <td
      className={`whitespace-nowrap px-4 py-1.5 text-right font-mono text-xs tabular-nums ${color}`}
    >
      {to === from ? "0" : formatBytesChange(from, to)}
    </td>
  );
}

function Footer({
  shown,
  total,
  what,
  children,
}: {
  shown: number;
  total: number;
  what: string;
  children?: React.ReactNode;
}) {
  if (shown >= total) return null;
  return (
    <p className="mt-2 text-xs text-muted-foreground">
      Showing {formatNumber(shown)} of {formatNumber(total)} {what} that changed. {children}
    </p>
  );
}

function formatCounts(from: number, to: number): string {
  return from === to ? formatNumber(to) : `${formatNumber(from)} → ${formatNumber(to)}`;
}

function formatCountChange(from: number, to: number): string {
  return `${to < from ? "−" : "+"}${formatNumber(Math.abs(to - from))}`;
}
