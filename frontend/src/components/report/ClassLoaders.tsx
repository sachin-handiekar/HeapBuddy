import { useQuery } from "@tanstack/react-query";
import { api, formatBytes, formatNumber, formatPercent } from "@/lib/api";
import type { ClassLoaderEntry } from "@/lib/mockData";
import { ReferenceChain } from "@/components/report/ReferenceChain";
import { Skeleton } from "@/components/ui/skeleton";

type Inspect = (t: { className: string; identityHash?: string }) => void;

export function ClassLoaders({ reportId, onInspect }: { reportId: string; onInspect: Inspect }) {
  const { data, isLoading, error } = useQuery({
    queryKey: ["classloaders", reportId],
    queryFn: () => api.getClassLoaders(reportId),
    staleTime: 60_000,
  });
  const leaked = data?.loaders.filter((l) => l.leak) ?? [];

  return (
    <div className="mx-auto max-w-6xl px-4 py-8 sm:px-6 sm:py-10">
      <div className="mb-6">
        <h1 className="text-xl font-semibold tracking-tight sm:text-2xl">Class Loaders</h1>
        <p className="mt-1 text-sm text-muted-foreground">
          Which loader defined how many classes, and applications that stayed in memory after a
          redeploy.
        </p>
      </div>

      {error ? (
        <p className="text-sm text-destructive">{(error as Error).message}</p>
      ) : isLoading || !data ? (
        <Skeleton className="h-96 w-full rounded-xl" />
      ) : (
        <div className="space-y-6">
          {leaked.map((l) => (
            <LeakedLoader key={l.id} loader={l} onInspect={onInspect} />
          ))}
          <div className="overflow-x-auto rounded-xl border border-border bg-card">
            <table className="w-full text-sm">
              <thead className="border-b border-border text-left text-xs text-muted-foreground">
                <tr>
                  <th className="px-4 py-2 font-medium">Class loader</th>
                  <th className="px-4 py-2 text-right font-medium">Classes</th>
                  <th className="px-4 py-2 text-right font-medium">Instances</th>
                  <th className="px-4 py-2 text-right font-medium">Instance size</th>
                  <th className="px-4 py-2 text-right font-medium">Retained</th>
                </tr>
              </thead>
              <tbody>
                {data.loaders.map((l) => (
                  <tr key={l.id} className="border-b border-border last:border-b-0">
                    <td className="px-4 py-2 font-mono text-xs">
                      {l.id ? (
                        <button
                          onClick={() => onInspect({ className: l.className, identityHash: l.id })}
                          className="text-left text-[color:var(--accent-violet)] hover:underline"
                        >
                          {l.className}
                        </button>
                      ) : (
                        "Bootstrap loader"
                      )}
                      {l.name && <span className="text-muted-foreground"> “{l.name}”</span>}
                    </td>
                    <td className="px-4 py-2 text-right font-mono text-xs">
                      {formatNumber(l.classes)}
                    </td>
                    <td className="px-4 py-2 text-right font-mono text-xs">
                      {formatNumber(l.instances)}
                    </td>
                    <td className="px-4 py-2 text-right font-mono text-xs">
                      {formatBytes(l.instanceBytes)}
                    </td>
                    <td className="px-4 py-2 text-right font-mono text-xs">
                      {l.id ? formatBytes(l.retainedBytes) : "—"}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {data.total > data.loaders.length && (
            <p className="text-xs text-muted-foreground">
              Showing {formatNumber(data.loaders.length)} of {formatNumber(data.total)} class
              loaders.
            </p>
          )}
        </div>
      )}
    </div>
  );
}

function LeakedLoader({ loader, onInspect }: { loader: ClassLoaderEntry; onInspect: Inspect }) {
  const stopped = loader.leak === "stopped";
  return (
    <section
      className={`rounded-xl border bg-card p-5 ${
        stopped ? "border-destructive/40" : "border-[color:var(--warning)]/40"
      }`}
    >
      <h2 className="font-semibold">
        {stopped ? "Leaked class loader" : "Possibly leaked class loader"}
        <span className="ml-2 font-mono text-xs font-normal text-muted-foreground">
          {formatBytes(loader.retainedBytes)} · {formatPercent(loader.percentOfHeap)} of live heap
        </span>
      </h2>
      <p className="mt-1 text-sm text-muted-foreground">
        {stopped
          ? `Its web application is ${loader.state}, but something still refers to it, so all of its classes and static data stay in memory.`
          : `${formatNumber(loader.duplicateClasses)} of its ${formatNumber(loader.classes)} classes were also loaded by another loader of the same type. This happens when an application is redeployed and the old one can't be freed. It is harmless if the application is meant to run more than once, or if this is the current copy.`}
      </p>
      <div className="mb-2 mt-4 text-[10px] uppercase tracking-wider text-muted-foreground">
        What keeps it loaded
      </div>
      {loader.path.length > 0 ? (
        <ReferenceChain steps={loader.path} onInspect={onInspect} />
      ) : (
        <p className="text-sm text-muted-foreground">
          No GC root leads to it, so the JVM can unload it at the next full collection.
        </p>
      )}
    </section>
  );
}
