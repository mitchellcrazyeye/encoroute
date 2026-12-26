import { useRef } from "react";
import { Cloud, HardDrive, RefreshCw } from "lucide-react";
import { get } from "../api/client";
import type { StorageUsage } from "../api/types";
import { ago, bytes } from "../lib/format";
import { ErrorNote, cx, useAsync } from "./ui";

// One colour per data folder, in the order the API lists them.
const COLORS: Record<string, string> = {
  recordings: "#38bdf8", media: "#a78bfa", dvr: "#34d399", timelapse: "#fbbf24", "timelapse-exports": "#f59e0b",
  clips: "#f472b6", storage: "#60a5fa", slates: "#94a3b8", database: "#2dd4bf", other: "#64748b",
};
const OTHER_DISK = "#3b4354";

function pct(n: number, of: number) { return of > 0 ? Math.max(0, Math.min(100, (n / of) * 100)) : 0; }

function Bar({ parts, total }: { parts: { key: string; bytes: number; color: string; label: string }[]; total: number }) {
  return (
    <div className="flex h-3 w-full overflow-hidden rounded-full bg-panel-2 ring-1 ring-line">
      {parts.filter((p) => p.bytes > 0).map((p) => (
        <div key={p.key} title={`${p.label}: ${bytes(p.bytes)}`} style={{ width: `${pct(p.bytes, total)}%`, background: p.color, minWidth: 2 }} />
      ))}
    </div>
  );
}

function DiskCard({ u }: { u: StorageUsage }) {
  const { disk, local } = u;
  const cats = local.categories.filter((c) => c.bytes > 0);
  const total = disk?.total ?? local.bytes;
  const freePct = disk ? pct(disk.free, disk.total) : 100;
  const tone = freePct < 10 ? "text-bad" : freePct < 20 ? "text-warn" : "text-live";
  const otherOnDisk = disk ? Math.max(0, disk.used - local.bytes) : 0;
  return (
    <div className="card p-4 md:p-5 space-y-4">
      <div className="flex flex-col sm:flex-row sm:items-start justify-between gap-3 sm:gap-4">
        <div className="flex items-center gap-3">
          <HardDrive size={20} className="text-ink-2" />
          <div>
            <div className="font-semibold">This server's disk</div>
            <div className="text-xs text-ink-3">Recordings, the DVR buffer, media, timelapses and the database · scanned {ago(local.scanned_at)}</div>
          </div>
        </div>
        {disk && (
          <div className="sm:text-right">
            <div className={cx("text-2xl font-semibold tabular-nums whitespace-nowrap", tone)}>{bytes(disk.free)} <span className="text-sm font-normal text-ink-2">free</span></div>
            <div className="text-xs text-ink-3">of {bytes(disk.total)} · {freePct.toFixed(0)}% left</div>
          </div>
        )}
      </div>
      <Bar total={total} parts={[
        ...cats.map((c) => ({ key: c.key, bytes: c.bytes, color: COLORS[c.key] ?? OTHER_DISK, label: c.label })),
        { key: "_other", bytes: otherOnDisk, color: OTHER_DISK, label: "Other files on the disk (system, Docker images)" },
      ]} />
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-4 gap-x-6 gap-y-2.5 text-sm">
        <div className="sm:col-span-2 lg:col-span-4 flex flex-wrap items-baseline gap-x-2 text-ink-2">
          <span className="font-medium text-ink">Encoroute is using {bytes(local.bytes)}</span>
          {disk && <span className="text-xs text-ink-3">· {bytes(otherOnDisk)} is other files on the disk (system, Docker images)</span>}
        </div>
        {cats.map((c) => (
          <div key={c.key} className="flex items-center gap-2 min-w-0">
            <span className="h-2.5 w-2.5 rounded-sm shrink-0" style={{ background: COLORS[c.key] ?? OTHER_DISK }} />
            <span className="truncate text-ink-2">{c.label}</span>
            <span className="ml-auto mono text-xs tabular-nums">{bytes(c.bytes)}</span>
          </div>
        ))}
      </div>
    </div>
  );
}

function TargetCard({ t }: { t: StorageUsage["targets"][number] }) {
  const max = Math.max(1, ...t.groups.map((g) => g.bytes));
  return (
    <div className="card p-4 md:p-5 space-y-3">
      <div className="flex items-start justify-between gap-3">
        <div className="flex items-center gap-3 min-w-0">
          {t.kind === "s3" ? <Cloud size={20} className="text-ink-2 shrink-0" /> : <HardDrive size={20} className="text-ink-2 shrink-0" />}
          <div className="min-w-0">
            <div className="font-semibold truncate">{t.name}</div>
            <div className="mono text-xs text-ink-3 truncate">{t.location}</div>
          </div>
        </div>
        {!t.error && (
          <div className="text-right shrink-0">
            <div className="text-2xl font-semibold tabular-nums">{bytes(t.bytes)}</div>
            <div className="text-xs text-ink-3">{t.objects.toLocaleString()} {t.kind === "s3" ? "object" : "file"}{t.objects === 1 ? "" : "s"}{t.truncated ? " (stopped counting, more stored)" : ""}</div>
          </div>
        )}
      </div>
      {t.error ? <div className="text-sm text-bad">{t.error}</div> : t.groups.length ? (
        <div className="space-y-1.5">
          {t.groups.map((g) => (
            <div key={g.name} className="grid grid-cols-[minmax(0,10rem)_1fr_auto] items-center gap-3 text-sm">
              <span className="mono text-xs text-ink-2 truncate">{g.name}/</span>
              <div className="h-1.5 rounded-full bg-panel-2"><div className="h-full rounded-full bg-accent" style={{ width: `${pct(g.bytes, max)}%`, minWidth: 2 }} /></div>
              <span className="mono text-xs tabular-nums text-ink-2">{bytes(g.bytes)} · {g.objects.toLocaleString()}</span>
            </div>
          ))}
        </div>
      ) : <div className="text-sm text-ink-3">Nothing stored yet.</div>}
      <div className="text-xs text-ink-3">
        {t.kind === "s3" ? "No size limit: the provider bills for what's stored. " : "Shares this server's disk. "}
        Counted {ago(t.scanned_at)}.
      </div>
    </div>
  );
}

export function StorageUsagePanel() {
  const force = useRef(false);
  const u = useAsync(() => {
    const q = force.current ? "?refresh=1" : "";
    force.current = false;
    return get<StorageUsage>(`storage/usage${q}`);
  });
  const refresh = () => { force.current = true; u.reload(); };
  return (
    <div className="p-4 md:p-6 space-y-4">
      <div className="flex items-center justify-between">
        <h2 className="text-sm font-semibold uppercase tracking-wide text-ink-3">Usage</h2>
        <button className="btn btn-sm" onClick={refresh} disabled={u.loading}>
          <RefreshCw size={12} className={cx(u.loading && "animate-spin")} /> {u.loading ? "Counting…" : "Refresh"}
        </button>
      </div>
      <ErrorNote error={u.error} />
      {u.data ? <>
        <DiskCard u={u.data} />
        {u.data.targets.length > 0 && <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">{u.data.targets.map((t) => <TargetCard key={t.id} t={t} />)}</div>}
      </> : u.loading && <div className="card p-5 text-sm text-ink-3">Counting what's stored… a large bucket can take a little while.</div>}
    </div>
  );
}
