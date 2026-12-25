import { ArrowRight, Server } from "lucide-react";
import type { GcRootStep } from "@/lib/mockData";

const KIND_GLYPH: Record<string, string> = {
  "gc-root": "◆",
  static: "S",
  field: ".",
  "array-element": "[]",
  "thread-local": "T",
  object: "○",
};

/** A chain of references from a GC root down to the object it keeps alive. */
export function ReferenceChain({
  steps,
  onInspect,
}: {
  steps: GcRootStep[];
  onInspect: (t: { className: string; identityHash?: string }) => void;
}) {
  return (
    <ol className="relative space-y-0">
      {steps.map((step, i) => {
        const isLast = i === steps.length - 1;
        return (
          <li key={i} className="relative pl-7">
            {!isLast && (
              <span className="absolute left-[11px] top-7 h-[calc(100%-1rem)] w-px bg-border" />
            )}
            <span
              className={`absolute left-0 top-1 grid h-6 w-6 place-items-center rounded-full border font-mono text-[10px] ${
                step.kind === "gc-root"
                  ? "border-[color:var(--warning)]/40 bg-[color:var(--warning)]/10 text-[color:var(--warning)]"
                  : isLast
                    ? "border-destructive/40 bg-destructive/10 text-destructive"
                    : "border-border bg-muted/40 text-muted-foreground"
              }`}
            >
              {step.kind === "gc-root" ? (
                <Server className="h-3 w-3" />
              ) : (
                (KIND_GLYPH[step.kind] ?? "○")
              )}
            </span>
            <button
              onClick={() =>
                onInspect({ className: step.className, identityHash: step.identityHash })
              }
              className="group block w-full rounded-md px-2 py-1 text-left transition-colors hover:bg-muted/40"
            >
              <div className="flex items-center gap-2 text-[11px] text-muted-foreground">
                <span>{step.label}</span>
                {step.detail && (
                  <span className="font-mono text-muted-foreground/70">{step.detail}</span>
                )}
                <ArrowRight className="ml-auto h-3 w-3 opacity-0 transition-opacity group-hover:opacity-100" />
              </div>
              <div className="truncate font-mono text-xs text-foreground/90">{step.className}</div>
            </button>
          </li>
        );
      })}
    </ol>
  );
}
