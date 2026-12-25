import { useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ChevronRight } from "lucide-react";
import { api, formatBytes, formatNumber, formatPercent } from "@/lib/api";
import type { LocalVariable, StackFrame, ThreadEntry } from "@/lib/mockData";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";

type Inspect = (t: { className: string; identityHash?: string }) => void;

export function Threads({ reportId, onInspect }: { reportId: string; onInspect: Inspect }) {
  const [filter, setFilter] = useState("");
  const { data, isLoading, error } = useQuery({
    queryKey: ["threads", reportId],
    queryFn: () => api.getThreads(reportId),
    staleTime: 60_000,
  });

  const threads = useMemo(() => {
    const q = filter.trim().toLowerCase();
    if (!data || !q) return data?.threads ?? [];
    return data.threads.filter(
      (t) =>
        t.name.toLowerCase().includes(q) ||
        t.frames.some((f) => `${f.className}.${f.method}`.toLowerCase().includes(q)),
    );
  }, [data, filter]);

  return (
    <div className="mx-auto max-w-6xl px-4 py-8 sm:px-6 sm:py-10">
      <div className="mb-6 flex flex-wrap items-end justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight sm:text-2xl">Threads</h1>
          <p className="mt-1 text-sm text-muted-foreground">
            What each thread was doing when the dump was taken, and the memory only it keeps alive.
          </p>
        </div>
        <Input
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          placeholder="Filter by thread or method"
          aria-label="Filter by thread or method"
          className="w-64"
        />
      </div>

      {error ? (
        <p className="text-sm text-destructive">{(error as Error).message}</p>
      ) : isLoading || !data ? (
        <Skeleton className="h-96 w-full rounded-xl" />
      ) : (
        <>
          <div className="overflow-hidden rounded-xl border border-border bg-card">
            {threads.map((t) => (
              <ThreadRow key={t.id} thread={t} onInspect={onInspect} />
            ))}
            {threads.length === 0 && (
              <p className="p-8 text-center text-sm text-muted-foreground">
                {data.total === 0 ? "The dump records no threads." : "No thread matches."}
              </p>
            )}
          </div>
          {data.total > data.threads.length && (
            <p className="mt-3 text-xs text-muted-foreground">
              Showing the {formatNumber(data.threads.length)} threads that retain the most, of{" "}
              {formatNumber(data.total)}.
            </p>
          )}
        </>
      )}
    </div>
  );
}

function ThreadRow({ thread, onInspect }: { thread: ThreadEntry; onInspect: Inspect }) {
  const [open, setOpen] = useState(false);
  const top = thread.frames[0];
  return (
    <div className="border-b border-border last:border-b-0">
      <button
        onClick={() => setOpen((o) => !o)}
        aria-expanded={open}
        className="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-muted/40"
      >
        <ChevronRight
          className={`h-4 w-4 shrink-0 text-muted-foreground transition-transform ${open ? "rotate-90" : ""}`}
        />
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-medium">{thread.name || "(unnamed)"}</div>
          <div className="truncate font-mono text-xs text-muted-foreground">
            {top ? `${top.className}.${top.method}` : "no Java stack"}
          </div>
        </div>
        <div className="shrink-0 text-right font-mono text-xs">
          <div>{formatBytes(thread.retainedBytes)}</div>
          <div className="text-muted-foreground">{formatPercent(thread.percentOfHeap)}</div>
        </div>
      </button>
      {open && (
        <div className="overflow-x-auto border-t border-border bg-muted/20 px-4 py-3 font-mono text-xs">
          <button
            onClick={() => onInspect({ className: thread.className, identityHash: thread.id })}
            className="mb-2 text-[color:var(--accent-violet)] hover:underline"
          >
            {thread.className} @ {thread.id}
          </button>
          {thread.frames.map((f, i) => (
            <div key={i} className="py-0.5">
              <div className="whitespace-nowrap">
                <span className="text-muted-foreground">at </span>
                {f.className}.{f.method}
                <span className="text-muted-foreground">({location(f)})</span>
              </div>
              <Locals locals={f.locals} onInspect={onInspect} />
            </div>
          ))}
          {thread.locals.length > 0 && (
            <div className="py-0.5">
              <div className="text-muted-foreground">Other references from its stack</div>
              <Locals locals={thread.locals} onInspect={onInspect} />
            </div>
          )}
        </div>
      )}
    </div>
  );
}

function Locals({ locals, onInspect }: { locals: LocalVariable[]; onInspect: Inspect }) {
  return (
    <ul className="pl-8">
      {locals.map((l) => (
        <li key={l.id} className="whitespace-nowrap">
          <button
            onClick={() => onInspect({ className: l.className, identityHash: l.id })}
            className="text-[color:var(--accent-violet)] hover:underline"
          >
            {l.className}
          </button>
          <span className="text-muted-foreground"> retains {formatBytes(l.retainedBytes)}</span>
        </li>
      ))}
    </ul>
  );
}

function location(f: StackFrame): string {
  if (f.line === -3) return "Native Method";
  if (!f.source) return "Unknown Source";
  return f.line > 0 ? `${f.source}:${f.line}` : f.source;
}
