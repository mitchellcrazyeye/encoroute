import { Fragment, useEffect, useRef, useState } from "react";
import { useSearchParams } from "react-router-dom";
import Hls from "hls.js";
import { Archive, ChevronRight, Download, Film, Scissors, Square, Trash2, CircleDot, RefreshCw } from "lucide-react";
import { del, download, get, post } from "../api/client";
import type { Clip, DVRArchiveInfo, DVRArchiveSpan, Input, List, Recording, StorageTarget } from "../api/types";
import { useAuth } from "../lib/auth";
import { useStats } from "../lib/live";
import { DeskLinks, SessionClips } from "../components/ClipPanels";
import { bytes, dateTime, duration } from "../lib/format";
import { Badge, Empty, ErrorNote, Field, PageHeader, Toggle, cx, toast, toastError, useAsync, usePoll } from "../components/ui";

type DVRInfo = { playlist_url: string; dvr: { oldest_at?: number; newest_at?: number; window_s: number; bytes: number; segments: number } };

const HOUR = 3600_000;
const days = (s?: number) => !s ? "until deleted" : s % 86400 === 0 ? `${s / 86400} day${s === 86400 ? "" : "s"}` : duration(s * 1000);
const pad = (n: number) => String(n).padStart(2, "0");
const localInput = (t: number) => { const d = new Date(t); return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`; };

function DVRPlayer({ input, storage }: { input: Input; storage: StorageTarget[] }) {
  const { can } = useAuth();
  const st = useStats(input.id, input.status);
  const video = useRef<HTMLVideoElement>(null);
  const hlsRef = useRef<Hls | null>(null);
  const [info, setInfo] = useState<DVRInfo>();
  const [liveErr, setLiveErr] = useState<unknown>();
  const [arch, setArch] = useState<DVRArchiveInfo>();
  const [source, setSource] = useState<"live" | "archive">("live");
  const [view, setView] = useState<{ from: number; to: number }>(); // archive range being played
  const [pos, setPos] = useState<number>(); // wall-clock ms of the playhead
  const [mark, setMark] = useState<{ in?: number; out?: number }>({});
  const [dest, setDest] = useState({ destination: "local", storage_id: "", precise: false });
  const [length, setLength] = useState(HOUR);
  const [title, setTitle] = useState("");
  const [opened] = useState(() => Date.now() - 12 * HOUR);

  const loadArchive = () => get<DVRArchiveInfo>(`inputs/${input.id}/dvr/archive`).then(setArch, () => setArch(undefined));
  useEffect(() => {
    setInfo(undefined); setLiveErr(undefined); setMark({}); setView(undefined); setSource("live");
    get<DVRInfo>(`inputs/${input.id}/dvr`).then(setInfo, (e) => { setLiveErr(e); setSource("archive"); });
    loadArchive();
  }, [input.id]); // eslint-disable-line react-hooks/exhaustive-deps

  const spans = arch?.archive.spans ?? [];
  // Open the archive on its most recent hour.
  useEffect(() => {
    if (source === "archive" && !view && spans.length) {
      const last = spans[spans.length - 1];
      setView({ from: Math.max(last.start_at, last.end_at - length), to: last.end_at });
    }
  }, [source, spans.length]); // eslint-disable-line react-hooks/exhaustive-deps

  const src = source === "live" ? info?.playlist_url
    : view && arch?.playlist_url ? `${arch.playlist_url}&from=${Math.floor(view.from)}&to=${Math.ceil(view.to)}` : undefined;

  useEffect(() => {
    setPos(undefined);
    if (!src || !video.current) return;
    const v = video.current;
    if (!Hls.isSupported()) { v.src = src; return; }
    const live = source === "live";
    const hls = new Hls(live ? { liveDurationInfinity: true, backBufferLength: Infinity, maxBufferLength: 20 } : { maxBufferLength: 30 });
    hlsRef.current = hls;
    hls.loadSource(src);
    hls.attachMedia(v);
    hls.on(Hls.Events.MANIFEST_PARSED, () => v.play().catch(() => {}));
    const t = setInterval(() => setPos(hls.playingDate?.getTime()), 250);
    return () => { clearInterval(t); hls.destroy(); hlsRef.current = null; };
  }, [src]); // eslint-disable-line react-hooks/exhaustive-deps

  const live = source === "live";
  const oldest = live ? (st?.dvr?.oldest_at ?? info?.dvr.oldest_at ?? 0) : (view?.from ?? 0);
  const newest = live ? (st?.dvr?.newest_at ?? info?.dvr.newest_at ?? Date.now()) : (view?.to ?? 1);
  const span = Math.max(1, newest - oldest);
  // Seek by wall clock using each fragment's program date, so gaps in the footage don't skew it.
  const seekTo = (wall: number) => {
    const v = video.current, h = hlsRef.current;
    if (!v || !h) return;
    const frags = h.levels?.[Math.max(0, h.currentLevel)]?.details?.fragments ?? [];
    let f = frags[0];
    for (const x of frags) { if ((x.programDateTime ?? Infinity) <= wall) f = x; else break; }
    if (f?.programDateTime) v.currentTime = f.start + Math.max(0, Math.min(f.duration, (wall - f.programDateTime) / 1000));
  };
  const pct = (t: number) => `${Math.max(0, Math.min(100, ((t - oldest) / span) * 100))}%`;

  const len = mark.in && mark.out ? Math.round((mark.out - mark.in) / 1000) : 0;
  const clip = async (quick?: number) => {
    try {
      const body: Record<string, unknown> = quick ? { seconds: quick, ...dest } : { start_at: Math.round(mark.in!), end_at: Math.round(mark.out!), ...dest };
      if (!body.storage_id) delete body.storage_id;
      if (title.trim()) body.title = title.trim();
      await post(`inputs/${input.id}/clip`, body);
      setTitle("");
      toast(`Clip queued (${quick ?? len} s). It shows in the list when ready.`);
    } catch (e) { toastError(e); }
  };
  const removeSpan = async (s: DVRArchiveSpan) => {
    if (!confirm(`Delete the archived footage from ${dateTime(s.start_at)} to ${dateTime(s.end_at)} (${bytes(s.bytes)}) from the bucket? This can't be undone.`)) return;
    try {
      await del(`inputs/${input.id}/dvr/archive?from=${s.start_at}&to=${s.end_at}`);
      toast(`Deleted the archived footage (${bytes(s.bytes)}).`);
      if (view && view.to > s.start_at && view.from < s.end_at) setView(undefined);
      loadArchive();
    } catch (e) { toastError(e); }
  };
  const openAt = (from: number) => {
    const s = spans.find((x) => x.end_at > from) ?? spans[spans.length - 1];
    if (!s) return;
    const start = Math.max(from, s.start_at);
    setMark({}); setSource("archive"); setView({ from: start, to: Math.min(start + length, s.end_at) });
  };

  if (liveErr && !arch?.archive.chunks) return <div className="p-4 md:p-6"><ErrorNote error={liveErr} /></div>;
  const hasArchive = !!arch?.archive.chunks;
  return (
    <div className="p-4 md:p-6 grid grid-cols-1 lg:grid-cols-[1fr_320px] gap-4 md:gap-5 max-w-[1400px]">
      <div className="space-y-3">
        {(hasArchive || input.dvr_archive_storage_id) && (
          <div className="inline-flex rounded-md border border-line p-0.5 text-xs">
            {([["live", "Live window"], ["archive", "Archive"]] as const).map(([k, l]) => (
              <button key={k} disabled={k === "live" && !info} onClick={() => { setMark({}); setSource(k); }}
                className={cx("px-3 h-7 rounded", source === k ? "bg-panel-2 text-ink" : "text-ink-3 hover:text-ink disabled:opacity-40")}>{l}</button>
            ))}
          </div>
        )}
        <div className="relative bg-black rounded-lg overflow-hidden aspect-video">
          <video ref={video} controls muted playsInline className="w-full h-full" />
          {!live && !view && <div className="absolute inset-0 grid place-items-center text-sm text-ink-3 p-4 text-center">
            {hasArchive ? "Pick a time in the archive to play it." : "Nothing is archived yet. Footage is uploaded once it is older than the window."}</div>}
        </div>
        {!live && (
          <div className="card p-3 flex flex-wrap items-end gap-2">
            <Field label="Play from" className="flex-1 min-w-[190px]">
              <input className="input" type="datetime-local" value={view ? localInput(view.from) : ""}
                min={arch?.archive.oldest_at ? localInput(arch.archive.oldest_at) : undefined}
                onChange={(e) => e.target.value && openAt(new Date(e.target.value).getTime())} />
            </Field>
            <Field label="Length"><select className="input" value={length} onChange={(e) => { const l = +e.target.value; setLength(l); if (view) setView({ from: view.from, to: view.from + l }); }}>
              {[[15 * 60_000, "15 minutes"], [HOUR, "1 hour"], [3 * HOUR, "3 hours"], [6 * HOUR, "6 hours"], [12 * HOUR, "12 hours"]].map(([v, l]) => <option key={v} value={v}>{l}</option>)}
            </select></Field>
            <button className="btn" disabled={!view} onClick={() => view && setView({ from: view.from - length, to: view.from })}>← Earlier</button>
            <button className="btn" disabled={!view} onClick={() => view && setView({ from: view.to, to: view.to + length })}>Later →</button>
          </div>
        )}
        <div className="card p-3 space-y-2">
          <div className="flex justify-between text-[11px] text-ink-3 mono gap-2">
            <span>{oldest ? dateTime(oldest) : "—"}</span>
            <span className="text-ink text-center">{pos ? new Date(pos).toLocaleTimeString() : "—"}{pos && live ? ` · ${duration(Date.now() - pos)} behind live` : pos ? ` · ${new Date(pos).toLocaleDateString()}` : ""}</span>
            <span>{live ? "live" : view ? dateTime(newest) : "—"}</span>
          </div>
          <div className="relative h-8 rounded bg-panel-2 cursor-pointer overflow-hidden" onClick={(e) => {
            const r = e.currentTarget.getBoundingClientRect();
            seekTo(oldest + ((e.clientX - r.left) / r.width) * span);
          }}>
            {!live && spans.filter((s) => s.end_at > oldest && s.start_at < newest).map((s) => (
              <div key={s.start_at} className="absolute top-0 bottom-0 bg-ink-3/20" style={{ left: pct(s.start_at), width: `calc(${pct(s.end_at)} - ${pct(s.start_at)})` }} />
            ))}
            {mark.in && mark.out && (
              <div className="absolute top-0 bottom-0 bg-accent/25 border-x border-accent" style={{ left: pct(mark.in), width: `calc(${pct(mark.out)} - ${pct(mark.in)})` }} />
            )}
            {pos && <div className="absolute top-0 bottom-0 w-0.5 bg-bad" style={{ left: pct(pos) }} />}
          </div>
          <div className="flex flex-wrap gap-2 items-center">
            <button className="btn btn-sm" disabled={!pos} onClick={() => setMark({ ...mark, in: pos })}>Mark in</button>
            <button className="btn btn-sm" disabled={!pos} onClick={() => setMark({ ...mark, out: pos })}>Mark out</button>
            <span className="text-xs text-ink-3 mono">
              {mark.in ? new Date(mark.in).toLocaleTimeString() : "--:--:--"} → {mark.out ? new Date(mark.out).toLocaleTimeString() : "--:--:--"}
              {len > 0 && ` · ${len} s`}
            </span>
            <div className="flex-1" />
            {live && <button className="btn btn-sm" onClick={() => seekTo(Date.now())}>Go live</button>}
          </div>
        </div>
      </div>
      <div className="space-y-4">
        <div className="card p-4 space-y-3">
          <div className="font-semibold flex items-center gap-2"><Scissors size={14} /> Clip</div>
          <Field label="Title (optional)"><input className="input" value={title} maxLength={120} placeholder="e.g. Final whistle" onChange={(e) => setTitle(e.target.value)} /></Field>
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
          {live && <div className="grid grid-cols-3 gap-1.5">
            {[15, 30, 60].map((s) => <button key={s} className="btn btn-sm" disabled={!can("clips:write")} onClick={() => clip(s)}>Last {s} s</button>)}
          </div>}
        </div>
        <SessionClips inputId={input.id} live={!!st?.live && !!st.since} since={st?.live && st.since ? st.since : opened} />
        {can("clips:write") && input.dvr_enabled && <DeskLinks inputId={input.id} inputName={input.name} hasArchive={!!input.dvr_archive_storage_id || hasArchive} />}
        {info && <div className="card p-4 text-xs text-ink-2 space-y-1">
          <div className="font-semibold text-ink mb-1">Live window</div>
          <div>Window: {duration((info.dvr.window_s ?? 0) * 1000)}</div>
          <div>Holding: {duration(st?.dvr?.oldest_at ? (st.dvr.newest_at ?? 0) - st.dvr.oldest_at : 0)} · {bytes(st?.dvr?.bytes ?? info.dvr.bytes)}</div>
          <div className="text-ink-3">Segments are stored as received; clips and recordings are cut from them without encoding.</div>
        </div>}
        {(hasArchive || input.dvr_archive_storage_id) && (
          <div className="card p-4 text-xs text-ink-2 space-y-2">
            <div className="font-semibold text-ink flex items-center gap-2"><Archive size={14} /> Archive
              <button className="btn btn-ghost btn-sm ml-auto" title="Refresh" onClick={loadArchive}><RefreshCw size={12} /></button></div>
            <div>{arch?.storage_name ? <>In <b className="text-ink">{arch.storage_name}</b>, kept {days(arch.keep_s)}</> : "Archiving is off for this input"}</div>
            <div>{bytes(arch?.archive.bytes)} in {arch?.archive.chunks ?? 0} files
              {arch?.archive.oldest_at ? <> · since {dateTime(arch.archive.oldest_at)}</> : null}</div>
            {!!arch?.archive.pending && <div className="text-ink-3">{arch.archive.pending} waiting to upload (playable from this server meanwhile)</div>}
            {!!arch?.archive.failed && <div className="text-warn">{arch.archive.failed} failed to upload. The footage is kept here and retried every 6 hours; check the storage target.</div>}
            {spans.length > 0 && <div className="pt-1 space-y-1 max-h-72 overflow-y-auto">
              {[...spans].reverse().map((s) => (
                <div key={s.start_at} className="flex items-center gap-1.5 rounded px-1.5 py-1 hover:bg-panel-2">
                  <button className="flex-1 text-left" onClick={() => openAt(Math.max(s.start_at, s.end_at - length))}>
                    <div className="text-ink">{dateTime(s.start_at)}</div>
                    <div className="text-ink-3">{duration(s.end_at - s.start_at)} · {bytes(s.bytes)}</div>
                  </button>
                  {can("recordings:write") && <button className="btn btn-ghost btn-sm" title="Delete from the bucket" onClick={() => removeSpan(s)}><Trash2 size={12} /></button>}
                </div>
              ))}
            </div>}
          </div>
        )}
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
  const dvrInputs = all.filter((i) => i.dvr_enabled || i.dvr_archive_storage_id);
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
      {tab === "dvr" && (selInput && (selInput.dvr_enabled || selInput.dvr_archive_storage_id) ? <DVRPlayer input={selInput} storage={storage.data ?? []} /> :
        <Empty icon={<Film size={28} />} title={dvrInputs.length ? "Pick an input" : "No input has DVR turned on"}>Turn on “Rolling DVR buffer” in an input's settings on the signal matrix.</Empty>)}
      {tab === "clips" && <ClipsTab inputs={all} inputId={sel || undefined} />}
      {tab === "recordings" && <RecordingsTab inputs={all} inputId={sel || undefined} />}
    </div>
  );
}
