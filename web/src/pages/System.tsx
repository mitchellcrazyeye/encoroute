import { Cpu, ShieldCheck } from "lucide-react";
import { get } from "../api/client";
import type { ProcessorInfo } from "../api/types";
import { bytes, dateTime, duration } from "../lib/format";
import { Badge, PageHeader, usePoll, useAsync } from "../components/ui";

type Info = { version: string; go: string; os: string; arch: string; cpus: number; uptime_s: number; goroutines: number; heap_bytes: number; ws_clients: number; [k: string]: unknown };
type Caps = { ffmpeg: string; encoders: Record<string, boolean>; hardware: string[]; error?: string; probed_at: number };

export default function System() {
  const info = usePoll(() => get<Info>("system/info"), 5000);
  const enc = usePoll(() => get<{ video_encoders_running: number; data: ProcessorInfo[] }>("system/encoders"), 3000);
  const caps = useAsync(() => get<Caps>("system/capabilities"));
  const tls = useAsync(() => get<Record<string, unknown>>("system/tls").catch(() => null));
  const i = info.data;
  return (
    <div>
      <PageHeader title="System" sub={i ? `Encoroute ${i.version} · up ${duration(i.uptime_s * 1000)}` : undefined} />
      <div className="p-4 md:p-6 grid grid-cols-2 md:grid-cols-4 gap-3">
        {i && [["CPUs", i.cpus], ["Memory (heap)", bytes(i.heap_bytes)], ["Goroutines", i.goroutines], ["Dashboard connections", i.ws_clients]].map(([l, v]) => (
          <div key={String(l)} className="card p-3"><div className="label">{l}</div><div className="text-lg mono">{String(v)}</div></div>
        ))}
      </div>
      <h2 className="px-4 md:px-6 pb-2 text-[11px] font-semibold uppercase tracking-wider text-ink-2 flex items-center gap-2"><Cpu size={13} /> ffmpeg processes</h2>
      {enc.data?.data.length ? (
        <table className="table">
          <thead><tr><th>Why</th><th>Kind</th><th>State</th><th>Speed</th><th>Consumers</th><th>Since</th></tr></thead>
          <tbody>
            {enc.data.data.map((p) => (
              <tr key={p.key}>
                <td>{p.reason}{p.error && <div className="text-[11px] text-bad">{p.error}</div>}</td>
                <td>{p.video_encode ? <Badge tone="bad">video encode</Badge> : <Badge tone="accent">audio only</Badge>}</td>
                <td className="capitalize">{p.state}{p.restarts ? <span className="text-ink-3"> · {p.restarts} restarts</span> : null}</td>
                <td className={`mono ${p.speed && p.speed < 0.97 ? "text-bad" : ""}`}>{p.speed ? `${p.speed.toFixed(2)}×` : "—"}</td>
                <td className="mono">{p.consumers}</td>
                <td className="text-ink-2">{p.since ? duration(Date.now() - p.since) : "—"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <div className="px-4 md:px-6 pb-4 text-ink-3 text-xs">Nothing is being processed. Every route is passthrough right now.</div>}
      <div className="p-4 md:p-6 grid grid-cols-1 md:grid-cols-2 gap-4">
        <div className="card p-4 space-y-2">
          <div className="font-semibold">Encoders</div>
          <div className="text-xs text-ink-3 mono truncate">{caps.data?.ffmpeg}</div>
          <div className="text-xs">Hardware: {caps.data?.hardware?.length ? caps.data.hardware.map((h) => <Badge key={h} tone="live">{h}</Badge>) : <span className="text-ink-3">none detected (CPU encoding)</span>}</div>
          <div className="flex flex-wrap gap-1">{Object.entries(caps.data?.encoders ?? {}).map(([n, ok]) => <span key={n} className={`chip ${ok ? "bg-live/10 text-live" : "bg-line text-ink-3 line-through"} normal-case`}>{n}</span>)}</div>
          {caps.data?.probed_at ? <div className="text-[11px] text-ink-3">Probed {dateTime(caps.data.probed_at)}</div> : null}
        </div>
        <div className="card p-4 space-y-2">
          <div className="font-semibold flex items-center gap-2"><ShieldCheck size={14} /> TLS</div>
          <pre className="text-[11px] mono text-ink-2 whitespace-pre-wrap">{tls.data ? JSON.stringify(tls.data, null, 2) : "—"}</pre>
        </div>
      </div>
    </div>
  );
}
