import { useEffect, useMemo, useState } from "react";
import { Camera, Download, Film, Trash2 } from "lucide-react";
import { del, get, patch, post } from "../../api/client";
import type { ExportSettings, FrameList, List, Timelapse, TimelapseExport } from "../../api/types";
import { useAuth } from "../../lib/auth";
import { ago, bytes, dateTime } from "../../lib/format";
import { Badge, Drawer, Field, Section, Toggle, cx, toast, toastError, usePoll } from "../ui";
import { useGraphCtx } from "./data";

/** "every 30 s", "every 5 min", "every 2 h". */
export function every(s: number) {
  if (s < 60) return `every ${s} s`;
  if (s < 3600) return `every ${+(s / 60).toFixed(1)} min`;
  return `every ${+(s / 3600).toFixed(1)} h`;
}

export const intervalPresets: [number, string][] = [
  [1, "1 s"], [2, "2 s"], [5, "5 s"], [10, "10 s"], [30, "30 s"], [60, "1 min"], [300, "5 min"], [600, "10 min"], [1800, "30 min"], [3600, "1 h"],
];

function secs(s: number) {
  if (s < 90) return `${Math.round(s * 10) / 10} s`;
  if (s < 5400) return `${Math.round(s / 6) / 10} min`;
  if (s < 172800) return `${Math.round(s / 360) / 10} h`;
  return `${Math.round(s / 8640) / 10} days`;
}

const ranges: [string, number][] = [["Last hour", 3600e3], ["Last 24 h", 864e5], ["Last 7 days", 6048e5], ["All", 0]];

export function TimelapsePanel({ timelapse: t, onClose }: { timelapse: Timelapse; onClose: () => void }) {
  const { graph, reload } = useGraphCtx();
  const { can } = useAuth();
  const write = can("outputs:write");
  const route = graph.routes.find((r) => r.id === t.route_id);
  const input = graph.inputs.find((i) => i.id === route?.input_id);
  const s3 = graph.storage.filter((x) => x.kind === "s3");

  // Frames: a sample spread over the whole timelapse, for the scrubber.
  const [span, setSpan] = useState(0);
  const from = span ? Date.now() - span : 0;
  const frames = usePoll(() => get<FrameList>(`timelapses/${t.id}/frames?sample=400${from ? `&from=${from}` : ""}`), 15000, [t.id, span]);
  const list = frames.data?.data ?? [];
  const [pos, setPos] = useState<number | null>(null); // scrubber position (null = follow latest)
  const [mark, setMark] = useState<[number, number] | null>(null); // export range, indices into list
  useEffect(() => { setPos(null); setMark(null); }, [span]);
  const cur = list.length ? list[pos ?? list.length - 1] : undefined;
  const img = (id: number | string) => frames.data?.image_url.replace("{frame}", String(id));

  const exports = usePoll(() => get<List<TimelapseExport>>(`timelapses/${t.id}/exports`), 3000, [t.id]);

  // Export form.
  const [x, setX] = useState<ExportSettings & { by: "fps" | "duration" }>({ format: "mp4", fps: 30, duration_s: 30, step: 1, width: 0, quality: "high", deflicker: false, destination: "local", by: "fps" });
  const rangeIdx: [number, number] = mark ?? [0, Math.max(0, list.length - 1)];
  const total = frames.data?.count ?? 0; // frames in the chosen span
  // The scrubber shows a sample, so the frame count of a marked range is an estimate.
  const inRange = list.length > 1 && mark ? Math.max(1, Math.round(((rangeIdx[1] - rangeIdx[0]) / (list.length - 1)) * total)) : total;
  const est = useMemo(() => {
    const step = Math.max(1, x.step ?? 1);
    let n = Math.ceil(inRange / step);
    let fps = x.fps ?? 30;
    let st = step;
    if (x.by === "duration" && x.duration_s) {
      fps = n / x.duration_s;
      if (fps > 60) { st = step * Math.ceil(fps / 60); n = Math.ceil(inRange / st); fps = Math.min(60, n / x.duration_s); }
      fps = Math.max(fps, 0.5);
    }
    const len = n / fps;
    const realSpan = list.length > 1 ? (list[rangeIdx[1]].captured_at - list[rangeIdx[0]].captured_at) / 1000 : 0;
    return { n, fps, len, speed: realSpan > 0 && len > 0 ? realSpan / len : t.interval_s * fps * st };
  }, [x, inRange, list, rangeIdx, t.interval_s]);

  const startExport = async () => {
    const body: ExportSettings = { format: x.format, step: x.step, width: x.width || undefined, quality: x.quality, deflicker: x.deflicker, destination: x.destination };
    if (x.by === "fps") body.fps = x.fps; else body.duration_s = x.duration_s;
    if (mark && list.length) { body.from = list[rangeIdx[0]].captured_at; body.to = list[rangeIdx[1]].captured_at; }
    else if (span) body.from = from;
    if (x.destination !== "local") body.storage_id = x.storage_id || s3[0]?.id;
    try { await post(`timelapses/${t.id}/exports`, body); toast("Export started"); exports.reload(); } catch (e) { toastError(e); }
  };
  const download = async (id: string) => {
    try { const r = await get<{ url: string }>(`timelapse-exports/${id}/download?link=1`); window.location.href = r.url; } catch (e) { toastError(e); }
  };
  const removeExport = async (id: string) => {
    if (!confirm("Delete this export?")) return;
    try { await del(`timelapse-exports/${id}`); exports.reload(); } catch (e) { toastError(e); }
  };
  const capture = async () => {
    try { await post(`timelapses/${t.id}/capture`); toast("Frame saved"); frames.reload(); setPos(null); reload(); } catch (e) { toastError(e); }
  };

  // Settings form.
  const [f, setF] = useState(t);
  useEffect(() => setF(t), [t.id, t.updated_at]); // eslint-disable-line react-hooks/exhaustive-deps
  const keys = ["name", "enabled", "interval_s", "format", "quality", "width", "start_at", "end_at", "day_start", "day_end", "timezone", "keep_days"] as const;
  const dirty = keys.some((k) => (f[k] ?? "") !== (t[k] ?? ""));
  const set = <K extends keyof Timelapse>(k: K, v: Timelapse[K]) => setF({ ...f, [k]: v });
  const save = async () => {
    const body: Record<string, unknown> = {};
    for (const k of keys) if ((f[k] ?? "") !== (t[k] ?? "")) body[k] = f[k] ?? (k === "start_at" || k === "end_at" ? 0 : "");
    try { await patch(`timelapses/${t.id}`, body); toast("Timelapse saved"); reload(); } catch (e) { toastError(e); }
  };
  const remove = async () => {
    if (!confirm(`Delete "${t.name}" with its ${t.frames.count.toLocaleString()} frames and its exports? This cannot be undone.`)) return;
    try { await del(`timelapses/${t.id}`); onClose(); reload(); } catch (e) { toastError(e); }
  };
  const local = (ms?: number) => (ms ? new Date(ms - new Date(ms).getTimezoneOffset() * 60000).toISOString().slice(0, 16) : "");
  const perDay = 86400 / t.interval_s;
  const avg = t.frames.count ? t.frames.bytes / t.frames.count : 0;
  const st = t.status;

  return (
    <Drawer title={t.name} sub={`Timelapse · ${every(t.interval_s)} · from ${input?.name ?? "?"}`} onClose={onClose}
      actions={write && <button className="btn btn-ghost btn-sm text-bad" onClick={remove} title="Delete timelapse"><Trash2 size={14} /></button>}>
      <div className="p-4 pb-3 space-y-2 border-b border-line">
        <div className="aspect-video rounded-md bg-black grid place-items-center overflow-hidden">
          {cur ? <img src={img(cur.id)} alt="" className="w-full h-full object-contain" /> : <span className="text-ink-3 text-xs">No frames yet</span>}
        </div>
        {list.length > 1 && (
          <div className="space-y-1">
            <input type="range" className="w-full accent-[var(--color-accent)]" min={0} max={list.length - 1} value={pos ?? list.length - 1}
              onChange={(e) => setPos(+e.target.value === list.length - 1 ? null : +e.target.value)} />
            {mark && (
              <div className="relative h-1.5 rounded bg-line">
                <div className="absolute h-full rounded bg-accent/60" style={{ left: `${(rangeIdx[0] / (list.length - 1)) * 100}%`, width: `${((rangeIdx[1] - rangeIdx[0]) / (list.length - 1)) * 100}%` }} />
              </div>
            )}
          </div>
        )}
        <div className="flex items-center justify-between text-[11.5px] text-ink-2">
          <span className="mono">{cur ? dateTime(cur.captured_at) : "—"}{pos === null && cur ? " · latest" : ""}</span>
          {cur && <span className="text-ink-3">{cur.width}×{cur.height} · {bytes(cur.bytes)}</span>}
        </div>
        <div className="flex flex-wrap gap-1.5">
          {write && <button className="btn btn-sm" onClick={capture}><Camera size={12} /> Capture now</button>}
          {cur && <a className="btn btn-sm" href={`${img(cur.id)}&download=1`}><Download size={12} /> This frame</a>}
          {list.length > 1 && <>
            <button className="btn btn-sm" onClick={() => setMark([pos ?? list.length - 1, Math.max(pos ?? list.length - 1, rangeIdx[1])])} title="Start the export range at this frame">Mark start</button>
            <button className="btn btn-sm" onClick={() => setMark([Math.min(rangeIdx[0], pos ?? list.length - 1), pos ?? list.length - 1])} title="End the export range at this frame">Mark end</button>
            {mark && <button className="btn btn-sm btn-ghost" onClick={() => setMark(null)}>Clear</button>}
          </>}
        </div>
        <div className="flex gap-1">
          {ranges.map(([l, ms]) => <button key={l} className={cx("btn btn-sm flex-1", span === ms && "btn-primary")} onClick={() => setSpan(ms)}>{l}</button>)}
        </div>
        <div className="text-[11.5px] text-ink-3 space-y-0.5">
          <div>
            <Badge tone={st.state === "capturing" ? "live" : st.state === "error" ? "bad" : st.state === "waiting" ? "warn" : "neutral"}>{t.enabled ? st.state : "disabled"}</Badge>
            {" "}{t.frames.count.toLocaleString()} frames · {bytes(t.frames.bytes)}
            {t.frames.first_at ? ` · since ${dateTime(t.frames.first_at)}` : ""}
          </div>
          {st.error && <div className={st.state === "error" ? "text-bad" : "text-warn"}>{st.error}</div>}
          {st.next_capture_at && t.enabled && <div>Next frame {st.next_capture_at > Date.now() ? `in ${secs((st.next_capture_at - Date.now()) / 1000)}` : "now"}; last {ago(t.frames.last_at)}</div>}
          {st.effective_interval_s ? <div className="text-warn">Frames are {st.effective_interval_s} s apart: the source's keyframes are further apart than the interval.</div> : null}
          {avg > 0 && <div>About {bytes(avg * perDay)} a day at this interval.</div>}
        </div>
      </div>

      <Section title="Export video" right={exports.data?.data.some((e) => e.status === "processing") ? <Badge tone="accent">Exporting</Badge> : undefined}>
        <div className="text-xs text-ink-3">{mark ? "From the marked range." : span ? `From the ${ranges.find((r) => r[1] === span)?.[0].toLowerCase()}.` : "From every frame."} Exporting encodes video, at low priority.</div>
        <div className="grid grid-cols-4 gap-1">
          {(["mp4", "webm", "gif", "zip"] as const).map((fm) => (
            <button key={fm} className={cx("btn btn-sm", x.format === fm && "btn-primary")} onClick={() => setX({ ...x, format: fm })}>{fm === "zip" ? "Images" : fm.toUpperCase()}</button>
          ))}
        </div>
        {x.format !== "zip" && <>
          <div className="grid grid-cols-2 gap-1">
            <button className={cx("btn btn-sm", x.by === "fps" && "btn-primary")} onClick={() => setX({ ...x, by: "fps" })}>Set frame rate</button>
            <button className={cx("btn btn-sm", x.by === "duration" && "btn-primary")} onClick={() => setX({ ...x, by: "duration" })}>Fit a length</button>
          </div>
          <div className="grid grid-cols-3 gap-2">
            {x.by === "fps"
              ? <Field label="Frame rate"><select className="input" value={x.fps} onChange={(e) => setX({ ...x, fps: +e.target.value })}>{[5, 10, 12, 15, 24, 25, 30, 50, 60].map((v) => <option key={v} value={v}>{v} fps</option>)}</select></Field>
              : <Field label="Length (s)"><input className="input" type="number" min={1} max={3600} value={x.duration_s} onChange={(e) => setX({ ...x, duration_s: +e.target.value })} /></Field>}
            <Field label="Use frames"><select className="input" value={x.step} onChange={(e) => setX({ ...x, step: +e.target.value })}>{[1, 2, 3, 4, 5, 10, 20, 50, 100].map((v) => <option key={v} value={v}>{v === 1 ? "Every frame" : `Every ${v}th`}</option>)}</select></Field>
            <Field label="Size"><select className="input" value={x.width} onChange={(e) => setX({ ...x, width: +e.target.value })}>
              <option value={0}>{x.format === "gif" ? "Up to 640" : "Frame size"}</option>{[3840, 2560, 1920, 1280, 854, 640, 480, 320].map((v) => <option key={v} value={v}>{v} wide</option>)}</select></Field>
          </div>
          <div className="grid grid-cols-2 gap-2">
            <Field label="Quality"><select className="input" value={x.quality} onChange={(e) => setX({ ...x, quality: e.target.value as "high" })}><option value="high">High</option><option value="medium">Medium</option><option value="small">Small file</option></select></Field>
            <div className="pt-5"><Toggle checked={!!x.deflicker} onChange={(v) => setX({ ...x, deflicker: v })} label="Smooth flicker" hint="Evens out brightness jumps between frames." /></div>
          </div>
          <div className="rounded-md bg-panel-2 border border-line px-2.5 py-2 text-xs text-ink-2">
            ~{est.n.toLocaleString()} frames at {Math.round(est.fps * 10) / 10} fps → <b className="text-ink">{secs(est.len)}</b> of video, {Math.round(est.speed).toLocaleString()}× faster than real time
          </div>
        </>}
        {s3.length > 0 && (
          <div className="grid grid-cols-2 gap-2">
            <Field label="Save to"><select className="input" value={x.destination} onChange={(e) => setX({ ...x, destination: e.target.value as "local" })}>
              <option value="local">This server</option><option value="s3">Storage only</option><option value="both">Server and storage</option></select></Field>
            {x.destination !== "local" && <Field label="Storage"><select className="input" value={x.storage_id ?? s3[0].id} onChange={(e) => setX({ ...x, storage_id: e.target.value })}>
              {s3.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</select></Field>}
          </div>
        )}
        {write && <button className="btn btn-primary w-full" disabled={!total} onClick={startExport}><Film size={14} /> Export</button>}
        <div className="space-y-1.5">
          {(exports.data?.data ?? []).map((e) => (
            <div key={e.id} className="rounded-md border border-line px-2.5 py-2 text-xs">
              <div className="flex items-center gap-2">
                <span className="font-medium uppercase">{e.settings.format === "zip" ? "Images" : e.settings.format}</span>
                <span className="text-ink-3 flex-1 truncate">{e.frames.toLocaleString()} frames{e.duration_s ? ` · ${secs(e.duration_s)} · ${e.settings.fps} fps` : ""}{e.bytes ? ` · ${bytes(e.bytes)}` : ""}</span>
                {e.status === "ready" && <button className="btn btn-sm" onClick={() => download(e.id)} title="Download"><Download size={12} /></button>}
                {write && e.status !== "processing" && <button className="btn btn-sm btn-ghost text-bad" onClick={() => removeExport(e.id)} title="Delete export"><Trash2 size={12} /></button>}
              </div>
              {(e.status === "processing" || e.status === "pending") && (
                <div className="mt-1.5 h-1 rounded bg-line"><div className="h-full rounded bg-accent transition-all" style={{ width: `${Math.max(3, e.progress * 100)}%` }} /></div>
              )}
              <div className={cx("mt-1", e.status === "failed" ? "text-bad" : "text-ink-3")}>
                {e.status === "failed" ? e.error : e.status === "ready" ? `${e.object_key ? "In storage" + (e.has_local ? " and on the server" : "") : "On the server"} · ${ago(e.completed_at)}` : e.status === "pending" ? "Queued" : `Exporting ${Math.round(e.progress * 100)} %`}
              </div>
            </div>
          ))}
        </div>
      </Section>

      <Section title="Settings" collapsible defaultOpen={false}>
        <Field label="Name"><input className="input" value={f.name} onChange={(e) => set("name", e.target.value)} /></Field>
        <Toggle checked={f.enabled} onChange={(v) => set("enabled", v)} label="Capturing" hint="Off: no new frames; saved frames stay." />
        <div className="grid grid-cols-2 gap-2">
          <Field label="Interval"><select className="input" value={intervalPresets.some(([v]) => v === f.interval_s) ? f.interval_s : "custom"}
            onChange={(e) => e.target.value !== "custom" && set("interval_s", +e.target.value)}>
            {intervalPresets.map(([v, l]) => <option key={v} value={v}>Every {l}</option>)}<option value="custom">Custom</option></select></Field>
          <Field label="Seconds"><input className="input" type="number" min={1} max={86400} value={f.interval_s} onChange={(e) => set("interval_s", +e.target.value)} /></Field>
        </div>
        <div className="grid grid-cols-3 gap-2">
          <Field label="Format"><select className="input" value={f.format} onChange={(e) => set("format", e.target.value as "jpeg")}><option value="jpeg">JPEG</option><option value="png">PNG (lossless)</option><option value="webp">WebP</option></select></Field>
          <Field label="Quality"><input className="input" type="number" min={1} max={100} disabled={f.format === "png"} value={f.quality} onChange={(e) => set("quality", +e.target.value)} /></Field>
          <Field label="Size"><select className="input" value={f.width} onChange={(e) => set("width", +e.target.value)}><option value={0}>Source</option>{[3840, 2560, 1920, 1280, 854, 640].map((v) => <option key={v} value={v}>{v} wide</option>)}</select></Field>
        </div>
        <div className="pt-1 text-[11px] font-semibold uppercase tracking-wider text-ink-2">Schedule</div>
        <div className="grid grid-cols-2 gap-2">
          <Field label="Start"><input className="input" type="datetime-local" value={local(f.start_at)} onChange={(e) => set("start_at", e.target.value ? new Date(e.target.value).getTime() : 0)} /></Field>
          <Field label="Stop"><input className="input" type="datetime-local" value={local(f.end_at)} onChange={(e) => set("end_at", e.target.value ? new Date(e.target.value).getTime() : 0)} /></Field>
        </div>
        <div className="grid grid-cols-3 gap-2">
          <Field label="Daily from"><input className="input" type="time" value={f.day_start ?? ""} onChange={(e) => set("day_start", e.target.value)} /></Field>
          <Field label="Until"><input className="input" type="time" value={f.day_end ?? ""} onChange={(e) => set("day_end", e.target.value)} /></Field>
          <Field label="Time zone"><input className="input" value={f.timezone} onChange={(e) => set("timezone", e.target.value)} list="tz-list" /></Field>
        </div>
        <datalist id="tz-list">{[Intl.DateTimeFormat().resolvedOptions().timeZone, "UTC"].map((z) => <option key={z} value={z} />)}</datalist>
        <Field label="Keep frames for" hint="Older frames are deleted every hour. Exports are kept.">
          <select className="input" value={f.keep_days} onChange={(e) => set("keep_days", +e.target.value)}>
            <option value={0}>Forever</option>{[1, 3, 7, 14, 30, 90, 365].map((d) => <option key={d} value={d}>{d} day{d > 1 ? "s" : ""}</option>)}</select>
        </Field>
        <div className="text-xs text-ink-3">Stills come from the source's keyframes, so capturing never encodes video, even on a route with a transcode profile.</div>
        {write && dirty && <button className="btn btn-primary w-full" onClick={save}>Save</button>}
      </Section>
    </Drawer>
  );
}
