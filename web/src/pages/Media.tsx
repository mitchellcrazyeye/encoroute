import { Fragment, useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import Hls from "hls.js";
import { ChevronRight, Download, Film, Scissors, Square, Trash2, CircleDot, RefreshCw } from "lucide-react";
import { del, download, get, post } from "../api/client";
import type { Clip, Input, List, Recording, StorageTarget } from "../api/types";
import { useAuth } from "../lib/auth";
import { useStats } from "../lib/live";
import { bytes, dateTime, duration } from "../lib/format";
import { Badge, Empty, ErrorNote, Field, PageHeader, Toggle, cx, toast, toastError, useAsync, usePoll } from "../components/ui";

type DVRInfo = { playlist_url: string; dvr: { oldest_at?: number; newest_at?: number; window_s: number; bytes: number; segments: number } };

function DVRPlayer({ input, storage }: { input: Input; storage: StorageTarget[] }) {
  const { can } = useAuth();
  const st = useStats(input.id, input.status);
  const video = useRef<HTMLVideoElement>(null);
  const hlsRef = useRef<Hls | null>(null);
  const [info, setInfo] = useState<DVRInfo>();
  const [err, setErr] = useState<unknown>();
  const [pos, setPos] = useState<number>(); // wall-clock ms of the playhead
  const [mark, setMark] = useState<{ in?: number; out?: number }>({});
  const [dest, setDest] = useState({ destination: "local", storage_id: "", precise: false });

  useEffect(() => {
    setInfo(undefined); setErr(undefined); setMark({});
    get<DVRInfo>(`inputs/${input.id}/dvr`).then(setInfo, setErr);
  }, [input.id]);

  useEffect(() => {
    if (!info || !video.current) return;
    const v = video.current;
    if (!Hls.isSupported()) { v.src = info.playlist_url; return; }
    const hls = new Hls({ liveDurationInfinity: true, backBufferLength: Infinity, maxBufferLength: 20 });
    hlsRef.current = hls;
    hls.loadSource(info.playlist_url);
    hls.attachMedia(v);
    hls.on(Hls.Events.MANIFEST_PARSED, () => v.play().catch(() => {}));
    const t = setInterval(() => setPos(hls.playingDate?.getTime()), 250);
    return () => { clearInterval(t); hls.destroy(); hlsRef.current = null; };
  }, [info]);

  const oldest = st?.dvr?.oldest_at ?? info?.dvr.oldest_at ?? 0;
  const newest = st?.dvr?.newest_at ?? info?.dvr.newest_at ?? Date.now();
  const span = Math.max(1, newest - oldest);
  const seekTo = (wall: number) => {
    const v = video.current, h = hlsRef.current;
    if (!v || !h?.playingDate) return;
    v.currentTime = Math.max(0, v.currentTime + (wall - h.playingDate.getTime()) / 1000);
  };

  const len = mark.in && mark.out ? Math.round((mark.out - mark.in) / 1000) : 0;
  const clip = async (quick?: number) => {
    try {
      const body = quick
        ? { seconds: quick, ...dest }
        : { seconds: len, end_offset: Math.max(0, Math.round((Date.now() - mark.out!) / 1000)), ...dest };
      if (!body.storage_id) delete (body as Record<string, unknown>).storage_id;
      await post(`inputs/${input.id}/clip`, body);
      toast(`Clip queued (${body.seconds} s). It appears under Clips when ready.`);
    } catch (e) { toastError(e); }
  };

  if (err) return <div className="p-4 md:p-6"><ErrorNote error={err} /></div>;
  return (
    <div className="p-4 md:p-6 grid grid-cols-1 lg:grid-cols-[1fr_320px] gap-4 md:gap-5 max-w-[1400px]">
      <div className="space-y-3">
        <div className="relative bg-black rounded-lg overflow-hidden aspect-video">
          <video ref={video} controls muted playsInline className="w-full h-full" />
        </div>
        <div className="card p-3 space-y-2">
          <div className="flex justify-between text-[11px] text-ink-3 mono">
            <span>{dateTime(oldest)}</span>
            <span className="text-ink">{pos ? new Date(pos).toLocaleTimeString() : "—"}{pos ? ` · ${duration(Date.now() - pos)} behind live` : ""}</span>
            <span>live</span>
          </div>
          <div className="relative h-8 rounded bg-panel-2 cursor-pointer" onClick={(e) => {
            const r = e.currentTarget.getBoundingClientRect();
            seekTo(oldest + ((e.clientX - r.left) / r.width) * span);
          }}>
            {mark.in && mark.out && (
              <div className="absolute top-0 bottom-0 bg-accent/25 border-x border-accent"
                style={{ left: `${((mark.in - oldest) / span) * 100}%`, width: `${((mark.out - mark.in) / span) * 100}%` }} />
            )}
            {pos && <div className="absolute top-0 bottom-0 w-0.5 bg-bad" style={{ left: `${Math.min(100, ((pos - oldest) / span) * 100)}%` }} />}
          </div>
          <div className="flex gap-2 items-center">
            <button className="btn btn-sm" disabled={!pos} onClick={() => setMark({ ...mark, in: pos })}>Mark in</button>
            <button className="btn btn-sm" disabled={!pos} onClick={() => setMark({ ...mark, out: pos })}>Mark out</button>
            <span className="text-xs text-ink-3 mono">
              {mark.in ? new Date(mark.in).toLocaleTimeString() : "--:--:--"} → {mark.out ? new Date(mark.out).toLocaleTimeString() : "--:--:--"}
              {len > 0 && ` · ${len} s`}
            </span>
            <div className="flex-1" />
            <button className="btn btn-sm" onClick={() => seekTo(Date.now())}>Go live</button>
          </div>
        </div>
      </div>
      <div className="space-y-4">
        <div className="card p-4 space-y-3">
          <div className="font-semibold flex items-center gap-2"><Scissors size={14} /> Clip</div>
          <Field label="Save to"><select className="input" value={dest.destination} onChange={(e) => setDest({ ...dest, destination: e.target.value })}>
            <option value="local">This server</option><option value="s3">Object storage</option><option value="both">Both</option></select></Field>
          {dest.destination !== "local" && (
            <Field label="Storage target"><select className="input" value={dest.storage_id} onChange={(e) => setDest({ ...dest, storage_id: e.target.value })}>
              <option value="">Default</option>{storage.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</select></Field>
          )}
          <Toggle checked={dest.precise} onChange={(v) => setDest({ ...dest, precise: v })} label="Frame-accurate start"
            hint="Re-encodes the clip. Off: starts on the keyframe at or before your mark, no encoding." />
          <button className="btn btn-primary w-full" disabled={!can("clips:write") || len < 1 || len > 3600 || (mark.in ?? 0) > (mark.out ?? 0)} onClick={() => clip()}>
            Clip marked range{len > 0 ? ` (${len} s)` : ""}
          </button>
          <div className="grid grid-cols-3 gap-1.5">
            {[15, 30, 60].map((s) => <button key={s} className="btn btn-sm" disabled={!can("clips:write")} onClick={() => clip(s)}>Last {s} s</button>)}
          </div>
        </div>
        <div className="card p-4 text-xs text-ink-2 space-y-1">
          <div className="font-semibold text-ink mb-1">Buffer</div>
          <div>Window: {duration((info?.dvr.window_s ?? 0) * 1000)}</div>
          <div>Holding: {duration(span)} · {bytes(st?.dvr?.bytes ?? info?.dvr.bytes)}</div>
          <div className="text-ink-3">Segments are stored as received; clips and recordings are cut from them without encoding.</div>
        </div>
      </div>
    </div>
  );
}

function ClipsTab({ inputs, inputId }: { inputs: Input[]; inputId?: string }) {
  const { can } = useAuth();
  const q = inputId ? `?input_id=${inputId}&limit=100` : "?limit=100";
  const clips = usePoll(() => get<List<Clip>>(`clips${q}`), 3000, [q]);
  const name = (id: string) => inputs.find((i) => i.id === id)?.name ?? id;
  if (!clips.data?.data.length) return <Empty icon={<Scissors size={28} />} title="No clips yet">Clip from the DVR player, or call <span className="mono">POST /api/v1/streams/{"{id}"}/clip</span>.</Empty>;
  return (
    <table className="table">
      <thead><tr><th>Created</th><th>Input</th><th>Length</th><th>Saved to</th><th>Size</th><th>Status</th><th /></tr></thead>
      <tbody>
        {clips.data.data.map((c) => (
          <tr key={c.id}>
            <td>{dateTime(c.created_at)}</td>
            <td>{name(c.input_id)}</td>
            <td className="mono">{c.range_start_at && c.range_end_at ? `${((c.range_end_at - c.range_start_at) / 1000).toFixed(1)} s` : `${c.seconds} s`}{c.precise && <span className="text-ink-3"> · precise</span>}</td>
            <td className="text-ink-2">{c.destination === "local" ? "Server" : c.destination === "s3" ? "Storage" : "Both"}{c.object_key && <div className="text-[10.5px] text-ink-3 mono truncate max-w-56" title={c.object_key}>{c.object_key}</div>}</td>
            <td className="mono">{c.bytes ? bytes(c.bytes) : "—"}</td>
            <td><Badge tone={c.status === "ready" ? "live" : c.status === "failed" ? "bad" : "warn"}>{c.status}</Badge>{c.error && <div className="text-[11px] text-bad max-w-64 truncate" title={c.error}>{c.error}</div>}</td>
            <td className="text-right whitespace-nowrap">
              <button className="btn btn-sm" disabled={c.status !== "ready"} onClick={() => download(`clips/${c.id}/download`).catch(toastError)}><Download size={12} /> MP4</button>
              {can("recordings:write") && <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm("Delete this clip?")) { await del(`clips/${c.id}`).catch(toastError); clips.reload(); } }}><Trash2 size={13} /></button>}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function RecordingsTab({ inputs, inputId }: { inputs: Input[]; inputId?: string }) {
  const { can } = useAuth();
  const q = inputId ? `?input_id=${inputId}&limit=100` : "?limit=100";
  const recs = usePoll(() => get<List<Recording>>(`recordings${q}`), 4000, [q]);
  const [open, setOpen] = useState<string>();
  const detail = useAsync(() => (open ? get<Recording>(`recordings/${open}`) : Promise.resolve(undefined)), [open]);
  const name = (id: string) => inputs.find((i) => i.id === id)?.name ?? id;
  if (!recs.data?.data.length) return <Empty icon={<CircleDot size={28} />} title="No recordings yet">Turn on “Record every session” for an input, or press Record in its panel.</Empty>;
  return (
    <table className="table">
      <thead><tr><th>Started</th><th>Input</th><th>Trigger</th><th>Duration</th><th>Size</th><th>Status</th><th /></tr></thead>
      <tbody>
        {recs.data.data.map((r) => (
          <Fragment key={r.id}>
            <tr className="cursor-pointer" onClick={() => setOpen(open === r.id ? undefined : r.id)} title="Show files">
              <td><ChevronRight size={13} className={`inline -mt-0.5 mr-1 text-ink-3 transition-transform ${open === r.id ? "rotate-90" : ""}`} />{dateTime(r.started_at)}</td>
              <td>{name(r.input_id)}</td>
              <td className="text-ink-2 capitalize">{r.trigger}</td>
              <td className="mono">{r.status === "recording" ? duration(Date.now() - r.started_at) : duration(r.duration_ms)}</td>
              <td className="mono">{bytes(r.bytes)}</td>
              <td><Badge tone={r.status === "complete" ? "live" : r.status === "failed" ? "bad" : r.status === "recording" ? "bad" : "warn"}>{r.status === "recording" ? "● recording" : r.status}</Badge>
                {r.error && <div className="text-[11px] text-bad max-w-64 truncate" title={r.error}>{r.error}</div>}</td>
              <td className="text-right whitespace-nowrap" onClick={(e) => e.stopPropagation()}>
                {r.status === "recording" && can("recordings:write") && <button className="btn btn-sm btn-danger" onClick={async () => { await post(`recordings/${r.id}/stop`).catch(toastError); recs.reload(); }}><Square size={11} /> Stop</button>}
                {r.status !== "recording" && r.status !== "finalizing" && can("recordings:write") &&
                  <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm("Delete this recording and its local files?")) { await del(`recordings/${r.id}`).catch(toastError); recs.reload(); } }}><Trash2 size={13} /></button>}
              </td>
            </tr>
            {open === r.id && (
              <tr><td colSpan={7} className="bg-panel-2/30">
                {detail.data?.files?.length ? detail.data.files.map((f) => (
                  <div key={f.id} className="flex items-center gap-3 py-1 text-xs">
                    <span className="mono text-ink-3">#{f.seq}</span>
                    <span>{dateTime(f.start_at)}</span>
                    <span className="mono">{duration(f.duration_ms)}</span>
                    <span className="mono">{bytes(f.bytes)}</span>
                    <span className="text-ink-3">{f.has_local ? "server" : ""}{f.has_local && f.object_key ? " + " : ""}{f.object_key ? "storage" : ""}</span>
                    <button className="btn btn-sm ml-auto" onClick={() => download(`recordings/${r.id}/files/${f.id}/download`).catch(toastError)}><Download size={12} /> {r.format === "mkv" ? "MKV" : "MP4"}</button>
                  </div>
                )) : <div className="text-xs text-ink-3">{r.status === "recording" ? "Files are written when the recording stops or rotates." : "No files."}</div>}
              </td></tr>
            )}
          </Fragment>
        ))}
      </tbody>
    </table>
  );
}

export default function Media() {
  const [params, setParams] = useSearchParams();
  const [tab, setTab] = useState<"dvr" | "clips" | "recordings">(params.get("tab") as "dvr" ?? "dvr");
  const inputs = useAsync(() => get<List<Input>>("inputs").then((r) => r.data));
  const storage = useAsync(() => get<List<StorageTarget>>("storage-targets").then((r) => r.data).catch(() => []));
  const all = inputs.data ?? [];
  const dvrInputs = all.filter((i) => i.dvr_enabled);
  const sel = params.get("input") ?? "";
  const selInput = all.find((i) => i.id === sel) ?? (tab === "dvr" ? dvrInputs[0] : undefined);
  return (
    <div>
      <PageHeader title="DVR, clips & recordings" sub="Scrub back through the rolling buffer, cut clips for social, and manage recordings."
        actions={<button className="btn" onClick={inputs.reload}><RefreshCw size={13} /></button>} />
      <div className="flex flex-wrap items-center gap-x-1 px-4 md:px-6 border-b border-line">
        {([["dvr", "DVR browser"], ["clips", "Clips"], ["recordings", "Recordings"]] as const).map(([k, l]) => (
          <button key={k} onClick={() => setTab(k)} className={cx("px-3 h-10 border-b-2 -mb-px whitespace-nowrap", tab === k ? "border-accent text-ink" : "border-transparent text-ink-3 hover:text-ink")}>{l}</button>
        ))}
        <div className="flex-1" />
        <select className="input w-full md:w-56 md:h-7 my-1.5" value={selInput?.id ?? ""} onChange={(e) => setParams(e.target.value ? { input: e.target.value } : {})}>
          {tab !== "dvr" && <option value="">All inputs</option>}
          {(tab === "dvr" ? dvrInputs : all).map((i) => <option key={i.id} value={i.id}>{i.name}</option>)}
        </select>
      </div>
      {tab === "dvr" && (selInput && selInput.dvr_enabled ? <DVRPlayer input={selInput} storage={storage.data ?? []} /> :
        <Empty icon={<Film size={28} />} title={dvrInputs.length ? "Pick an input" : "No input has DVR turned on"}>Turn on “Rolling DVR buffer” in an input's settings on the signal matrix.</Empty>)}
      {tab === "clips" && <ClipsTab inputs={all} inputId={sel || undefined} />}
      {tab === "recordings" && <RecordingsTab inputs={all} inputId={sel || undefined} />}
    </div>
  );
}
