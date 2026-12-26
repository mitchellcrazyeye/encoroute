import { useEffect, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { Check, Copy, X } from "lucide-react";

export function cx(...c: (string | false | null | undefined)[]) {
  return c.filter(Boolean).join(" ");
}

export function PageHeader({ title, sub, actions }: { title: string; sub?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-end justify-between gap-3 md:gap-4 px-4 md:px-6 pt-4 md:pt-5 pb-3 md:pb-4 border-b border-line">
      <div className="min-w-0">
        <h1 className="text-lg font-semibold tracking-tight">{title}</h1>
        {sub && <p className="text-ink-2 mt-0.5">{sub}</p>}
      </div>
      <div className="flex gap-2">{actions}</div>
    </div>
  );
}

export function Field({ label, hint, children, className }: { label: string; hint?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <label className={cx("block", className)}>
      <span className="label">{label}</span>
      {children}
      {hint && <span className="block text-[11.5px] text-ink-3 mt-1 leading-snug">{hint}</span>}
    </label>
  );
}

export function Toggle({ checked, onChange, label, hint, disabled }: {
  checked: boolean; onChange: (v: boolean) => void; label: ReactNode; hint?: ReactNode; disabled?: boolean;
}) {
  return (
    <label className={cx("flex items-start gap-3 cursor-pointer select-none", disabled && "opacity-50 pointer-events-none")}>
      <button type="button" role="switch" aria-checked={checked} onClick={() => onChange(!checked)}
        className={cx("mt-0.5 relative h-[18px] w-8 shrink-0 rounded-full transition-colors", checked ? "bg-accent" : "bg-line-2")}>
        <span className={cx("absolute top-0.5 h-3.5 w-3.5 rounded-full bg-white transition-all", checked ? "left-4" : "left-0.5")} />
      </button>
      <span>
        <span className="block text-ink">{label}</span>
        {hint && <span className="block text-[11.5px] text-ink-3 leading-snug">{hint}</span>}
      </span>
    </label>
  );
}

export function Modal({ title, onClose, children, footer, wide }: {
  title: ReactNode; onClose: () => void; children: ReactNode; footer?: ReactNode; wide?: boolean;
}) {
  useEffect(() => {
    const k = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", k);
    return () => window.removeEventListener("keydown", k);
  }, [onClose]);
  return createPortal(
    <div className="fixed inset-0 z-50 grid place-items-center bg-black/60 backdrop-blur-[2px] md:p-4" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      {/* Full screen on phones, a centred card on bigger screens. */}
      <div className={cx("card shadow-2xl w-full h-full md:h-auto max-h-full md:max-h-[90vh] flex flex-col rounded-none md:rounded-lg border-0 md:border pt-safe md:pt-0",
        wide ? "md:max-w-3xl" : "md:max-w-lg")}>
        <div className="flex items-center justify-between px-4 md:px-5 h-12 border-b border-line shrink-0">
          <h2 className="font-semibold truncate">{title}</h2>
          <button className="btn btn-ghost btn-sm" onClick={onClose} aria-label="Close"><X size={15} /></button>
        </div>
        <div className="p-4 md:p-5 overflow-y-auto space-y-4 flex-1">{children}</div>
        {footer && <div className="flex justify-end gap-2 px-4 md:px-5 py-3 border-t border-line shrink-0 pb-safe md:pb-3">{footer}</div>}
      </div>
    </div>,
    document.body,
  );
}

export function Drawer({ title, sub, onClose, children, actions }: {
  title: ReactNode; sub?: ReactNode; onClose: () => void; children: ReactNode; actions?: ReactNode;
}) {
  return (
    // A side panel on bigger screens; on phones it covers the whole screen, header included.
    <aside className="fixed inset-0 z-40 md:absolute md:inset-auto md:right-0 md:top-0 md:bottom-0 md:z-20 md:w-[440px] max-w-full md:border-l border-line bg-panel shadow-2xl flex flex-col pt-safe md:pt-0">
      <div className="flex items-start justify-between gap-2 px-4 md:px-5 py-3 border-b border-line shrink-0">
        <div className="min-w-0">
          <div className="font-semibold truncate">{title}</div>
          {sub && <div className="text-ink-3 text-xs mt-0.5 truncate">{sub}</div>}
        </div>
        <div className="flex gap-1 shrink-0">
          {actions}
          <button className="btn btn-ghost btn-sm" onClick={onClose} aria-label="Close"><X size={15} /></button>
        </div>
      </div>
      <div className="flex-1 overflow-y-auto pb-safe">{children}</div>
    </aside>
  );
}

export function Section({ title, children, right, collapsible, defaultOpen = true }: {
  title: ReactNode; children: ReactNode; right?: ReactNode; collapsible?: boolean; defaultOpen?: boolean;
}) {
  const [open, setOpen] = useState(defaultOpen);
  return (
    <section className="border-b border-line">
      <div className={cx("flex items-center justify-between px-5 h-10", collapsible && "cursor-pointer hover:bg-panel-2/50")}
        onClick={() => collapsible && setOpen(!open)}>
        <h3 className="text-[11px] font-semibold uppercase tracking-wider text-ink-2 flex items-center gap-2">
          {collapsible && <span className={cx("transition-transform text-ink-3", open && "rotate-90")}>▸</span>}
          {title}
        </h3>
        <div onClick={(e) => e.stopPropagation()}>{right}</div>
      </div>
      {(!collapsible || open) && <div className="px-5 pb-4 space-y-3">{children}</div>}
    </section>
  );
}

export function Dot({ state }: { state: "live" | "warn" | "bad" | "idle" | "off" }) {
  const c = { live: "bg-live", warn: "bg-warn", bad: "bg-bad", idle: "bg-ink-3", off: "bg-line-2" }[state];
  return <span className={cx("inline-block h-2 w-2 rounded-full shrink-0", c, state === "live" && "pulse")} />;
}

export function ModeBadge({ mode }: { mode?: string }) {
  if (mode === "transcode") return <span className="chip bg-encode/15 text-encode" title="Video is encoded by a transcode profile">Encode</span>;
  if (mode === "audio") return <span className="chip bg-audio/15 text-audio" title="Audio is processed; video is copied">Audio</span>;
  return <span className="chip bg-live/10 text-live" title="Passthrough: nothing is encoded">Copy</span>;
}

export function Badge({ children, tone = "neutral" }: { children: ReactNode; tone?: "neutral" | "live" | "warn" | "bad" | "accent" }) {
  const c = {
    neutral: "bg-line text-ink-2", live: "bg-live/12 text-live", warn: "bg-warn/12 text-warn",
    bad: "bg-bad/12 text-bad", accent: "bg-accent/12 text-accent",
  }[tone];
  return <span className={cx("chip", c)}>{children}</span>;
}

export function CopyField({ value, label, secret }: { value: string; label?: string; secret?: boolean }) {
  const [done, setDone] = useState(false);
  const [shown, setShown] = useState(!secret);
  return (
    <div>
      {label && <span className="label">{label}</span>}
      <div className="flex gap-1">
        <input readOnly className="input mono text-xs" value={shown ? value : "•".repeat(Math.min(value.length, 32))}
          onFocus={(e) => e.currentTarget.select()} />
        {secret && <button type="button" className="btn btn-sm h-8" onClick={() => setShown(!shown)}>{shown ? "Hide" : "Show"}</button>}
        <button type="button" className="btn btn-sm h-8 w-8 px-0" title="Copy" onClick={async () => {
          await navigator.clipboard.writeText(value);
          setDone(true);
          setTimeout(() => setDone(false), 1200);
        }}>{done ? <Check size={14} className="text-live" /> : <Copy size={14} />}</button>
      </div>
    </div>
  );
}

export function Empty({ icon, title, children, action }: { icon?: ReactNode; title: string; children?: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex flex-col items-center justify-center text-center py-16 px-6">
      {icon && <div className="text-ink-3 mb-3">{icon}</div>}
      <div className="font-medium">{title}</div>
      {children && <div className="text-ink-3 mt-1 max-w-sm">{children}</div>}
      {action && <div className="mt-4">{action}</div>}
    </div>
  );
}

export function ErrorNote({ error }: { error: unknown }) {
  if (!error) return null;
  return <div className="rounded-md border border-bad/30 bg-bad/10 text-bad px-3 py-2 text-xs">{String((error as Error)?.message ?? error)}</div>;
}

export function Spark({ points, height = 36, color = "#38bdf8", max }: { points: number[]; height?: number; color?: string; max?: number }) {
  const w = 240;
  if (points.length < 2) return <div style={{ height }} className="rounded bg-panel-2/40" />;
  const top = Math.max(max ?? 0, ...points, 1);
  const d = points.map((v, i) => `${(i / (points.length - 1)) * w},${height - (v / top) * (height - 3) - 1}`).join(" ");
  return (
    <svg viewBox={`0 0 ${w} ${height}`} preserveAspectRatio="none" className="w-full block" style={{ height }}>
      <polyline points={`0,${height} ${d} ${w},${height}`} fill={color} fillOpacity={0.1} stroke="none" />
      <polyline points={d} fill="none" stroke={color} strokeWidth={1.5} vectorEffect="non-scaling-stroke" />
    </svg>
  );
}

// Toasts
type Toast = { id: number; text: string; tone: "ok" | "bad" };
let toasts: Toast[] = [];
const subs = new Set<(t: Toast[]) => void>();
export function toast(text: string, tone: "ok" | "bad" = "ok") {
  const t = { id: Date.now() + Math.random(), text, tone };
  toasts = [...toasts, t];
  subs.forEach((f) => f(toasts));
  setTimeout(() => {
    toasts = toasts.filter((x) => x.id !== t.id);
    subs.forEach((f) => f(toasts));
  }, tone === "bad" ? 6000 : 3000);
}
export const toastError = (e: unknown) => toast(String((e as Error)?.message ?? e), "bad");
export function Toasts() {
  const [list, setList] = useState<Toast[]>([]);
  useEffect(() => {
    subs.add(setList);
    return () => { subs.delete(setList); };
  }, []);
  return (
    <div className="fixed bottom-4 right-4 z-[60] space-y-2">
      {list.map((t) => (
        <div key={t.id} className={cx("card px-4 py-2.5 shadow-xl max-w-sm text-[13px] border-l-2", t.tone === "bad" ? "border-l-bad" : "border-l-live")}>{t.text}</div>
      ))}
    </div>
  );
}

export function useAsync<T>(fn: () => Promise<T>, deps: unknown[] = []) {
  const [state, set] = useState<{ data?: T; error?: unknown; loading: boolean }>({ loading: true });
  const [n, setN] = useState(0);
  useEffect(() => {
    let alive = true;
    set((s) => ({ ...s, loading: true }));
    fn().then((data) => alive && set({ data, loading: false }), (error) => alive && set({ error, loading: false }));
    return () => { alive = false; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, n]);
  return { ...state, reload: () => setN((x) => x + 1) };
}

export function usePoll<T>(fn: () => Promise<T>, ms: number, deps: unknown[] = []) {
  const r = useAsync(fn, deps);
  useEffect(() => {
    const t = setInterval(r.reload, ms);
    return () => clearInterval(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [ms, ...deps]);
  return r;
}
