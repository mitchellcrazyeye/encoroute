import { useCallback, useEffect, useRef, useState } from "react";
import { useParams } from "react-router-dom";
import Hls from "hls.js";
import { Check, Copy, Download, Loader2, Pause, Play, Radio, RotateCcw, RotateCw, Scissors, X } from "lucide-react";
import type { Clip, DVRArchiveSpan } from "../api/types";
import { duration } from "../lib/format";
import { cx, toast, toastError } from "../components/ui";

// The clip desk: a page for people without an account (a social team) to watch one input live,
// scrub back through its DVR window, and clip highlights to download. Everything goes through
// /api/v1/public/desks/{key}; the key is the link.

type DeskInfo = {
  name: string; input_name: string; live: boolean; since?: number; max_clip_s: number;
  allow_archive: boolean; allow_precise: boolean; expires_at?: number;
  dvr?: { oldest_at?: number; newest_at?: number; window_s: number; playlist_url: string; token_expires_at: number };
  archive?: { spans: DVRArchiveSpan[]; playlist_url: string };
};

class DeskError extends Error {}

async function call<T>(key: string, path: string, init?: RequestInit & { json?: unknown }): Promise<T> {
  const headers = new Headers(init?.headers);
  let body = init?.body;
  if (init?.json !== undefined) { headers.set("Content-Type", "application/json"); body = JSON.stringify(init.json); }
  const r = await fetch(`/api/v1/public/desks/${encodeURIComponent(key)}${path}`, { ...init, headers, body, credentials: "omit" });
  if (!r.ok) {
    let msg = `${r.status} ${r.statusText}`;
    try { const p = await r.json(); msg = p.detail || p.title || msg; } catch { /* not JSON */ }
    throw new DeskError(msg);
  }
  return r.json() as Promise<T>;
}

const HOUR = 3600_000;
const clipLen = (c: Clip) => c.range_start_at && c.range_end_at ? c.range_end_at - c.range_start_at : c.seconds * 1000;
const clock = (t?: number) => t ? new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }) : "--:--:--";
const secs = (ms: number) => `${Math.round(ms / 100) / 10} s`;

export default function Desk() {
  const { key = "" } = useParams();
  const [info, setInfo] = useState<DeskInfo>();
  const [fatal, setFatal] = useState<string>();
  const [clips, setClips] = useState<Clip[]>([]);
  const [source, setSource] = useState<"live" | { from: number; to: number }>("live");
  const [src, setSrc] = useState<string>();
  const video = useRef<HTMLVideoElement>(null);
  const hlsRef = useRef<Hls | null>(null);
  const [pos, setPos] = useState<number>();
  const [playing, setPlaying] = useState(false);
  const [mark, setMark] = useState<{ in?: number; out?: number }>({});
  const [title, setTitle] = useState("");
  const [precise, setPrecise] = useState(false);
  const [busy, setBusy] = useState(false);
  const [open, setOpen] = useState<Clip>();

  // Desk state, refreshed every 15 s. The playlist URL only changes when its token is close to expiring.
  const load = useCallback(() => call<DeskInfo>(key, "").then((d) => { setInfo(d); setFatal(undefined); }, (e) => setFatal(String(e.message ?? e))), [key]);
  useEffect(() => { load(); const t = setInterval(load, 15_000); return () => clearInterval(t); }, [load]);
  const loadClips = useCallback(() => call<{ data: Clip[] }>(key, "/clips").then((r) => setClips(r.data)).catch(() => {}), [key]);
  const pending = clips.some((c) => c.status === "pending" || c.status === "processing");
  useEffect(() => { loadClips(); const t = setInterval(loadClips, pending ? 2500 : 10_000); return () => clearInterval(t); }, [loadClips, pending]);

  useEffect(() => {
    if (!info) return;
    if (source === "live") {
      const d = info.dvr;
      setSrc((cur) => {
        if (!d) return undefined;
        const fresh = cur && cur.split("?")[0] === d.playlist_url.split("?")[0] && d.token_expires_at - Date.now() > 30 * 60_000 && cur.includes("dvr.m3u8");
        return fresh ? cur : d.playlist_url;
      });
    } else if (info.archive) {
      setSrc(`${info.archive.playlist_url}&from=${Math.floor(source.from)}&to=${Math.ceil(source.to)}`);
    }
  }, [info, source]);

  useEffect(() => {
    setPos(undefined);
    const v = video.current;
    if (!src || !v) return;
    if (!Hls.isSupported()) { v.src = src; v.play().catch(() => {}); return; }
    const live = source === "live";
    const hls = new Hls(live ? { liveDurationInfinity: true, backBufferLength: Infinity, maxBufferLength: 20 } : { maxBufferLength: 30 });
    hlsRef.current = hls;
    hls.loadSource(src);
    hls.attachMedia(v);
    hls.on(Hls.Events.MANIFEST_PARSED, () => {
      if (live) hls.once(Hls.Events.LEVEL_LOADED, () => { if (hls.liveSyncPosition) v.currentTime = hls.liveSyncPosition; });
      v.play().catch(() => {});
    });
    const t = setInterval(() => setPos(hls.playingDate?.getTime()), 200);
    return () => { clearInterval(t); hls.destroy(); hlsRef.current = null; };
  }, [src]); // eslint-disable-line react-hooks/exhaustive-deps

  const live = source === "live";
  const oldest = live ? (info?.dvr?.oldest_at ?? 0) : source.from;
  const newest = live ? Math.max(info?.dvr?.newest_at ?? 0, pos ?? 0) : source.to;
  const span = Math.max(1, newest - oldest);
  const pct = (t: number) => `${Math.max(0, Math.min(100, ((t - oldest) / span) * 100))}%`;
  const behind = live && pos ? Date.now() - pos : 0;

  const seekTo = (wall: number) => {
    const v = video.current, h = hlsRef.current;
    if (!v || !h) return;
    const frags = h.levels?.[Math.max(0, h.currentLevel)]?.details?.fragments ?? [];
    let f = frags[0];
    for (const x of frags) { if ((x.programDateTime ?? Infinity) <= wall) f = x; else break; }
    if (f?.programDateTime) v.currentTime = f.start + Math.max(0, Math.min(f.duration, (wall - f.programDateTime) / 1000));
  };
  const nudge = (s: number) => { const v = video.current; if (v) v.currentTime = Math.max(0, v.currentTime + s); };
  const goLive = () => {
    if (!live) { setMark({}); setSource("live"); return; }
    const v = video.current, h = hlsRef.current;
    if (v && h?.liveSyncPosition) v.currentTime = h.liveSyncPosition;
  };
  const toggle = () => { const v = video.current; if (v) (v.paused ? v.play().catch(() => {}) : v.pause()); };

  const len = mark.in && mark.out ? mark.out - mark.in : 0;
  const tooLong = !!info && len > info.max_clip_s * 1000;
  const valid = len >= 1000 && !tooLong;

  const make = async (range?: { start_at: number; end_at: number }) => {
    const r = range ?? (valid ? { start_at: Math.round(mark.in!), end_at: Math.round(mark.out!) } : undefined);
    if (!r || busy) return;
    setBusy(true);
    try {
      await call(key, "/clips", { method: "POST", json: { ...r, title: title.trim(), precise } });
      toast(`Clipping ${secs(r.end_at - r.start_at)}${title.trim() ? ` “${title.trim()}”` : ""}…`);
      setTitle(""); setMark({}); loadClips();
    } catch (e) { toastError(e); } finally { setBusy(false); }
  };
  const grab = (s: number) => {
    const end = Math.round(pos ?? Date.now());
    make({ start_at: end - s * 1000, end_at: end });
  };

  // Keyboard: I/O mark, space play/pause, ←/→ 5 s, L live, Enter clips. Not while typing.
  const keys = useRef({ pos, make, goLive, toggle });
  keys.current = { pos, make, goLive, toggle };
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement;
      if (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || e.metaKey || e.ctrlKey || e.altKey) return;
      const k = keys.current;
      switch (e.key.toLowerCase()) {
        case "i": if (k.pos) setMark((m) => ({ ...m, in: k.pos })); break;
        case "o": if (k.pos) setMark((m) => ({ ...m, out: k.pos })); break;
        case " ": e.preventDefault(); k.toggle(); break;
        case "arrowleft": nudge(e.shiftKey ? -1 : -5); break;
        case "arrowright": nudge(e.shiftKey ? 1 : 5); break;
        case "l": k.goLive(); break;
        case "enter": k.make(); break;
        default: return;
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  useEffect(() => { document.title = info ? `${info.input_name} · Clip desk` : "Clip desk"; }, [info]);

  if (fatal && !info) {
    return (
      <div className="min-h-full grid place-items-center p-6 bg-bg text-ink">
        <div className="max-w-sm text-center space-y-3">
          <div className="flex justify-center"><img src="/favicon.svg" alt="" className="size-7" /></div>
          <div className="text-lg font-semibold">This link isn't working</div>
          <div className="text-sm text-ink-3">{fatal}</div>
          <div className="text-sm text-ink-3">Ask whoever sent it for a new one.</div>
        </div>
      </div>
    );
  }
  if (!info) return <div className="min-h-full grid place-items-center bg-bg text-ink-3"><Loader2 className="animate-spin" /></div>;

  const spans = info.archive?.spans ?? [];
  return (
    <div className="min-h-full bg-bg text-ink pt-safe pb-safe">
      <header className="flex items-center gap-3 px-4 md:px-6 h-14 border-b border-line">
        <img src="/favicon.svg" alt="" className="size-7" />
        <div className="min-w-0">
          <div className="font-semibold truncate leading-tight">{info.input_name}</div>
          <div className="text-[11px] text-ink-3 truncate">Clip desk · {info.name}</div>
        </div>
        <span className={cx("ml-2 inline-flex items-center gap-1.5 rounded-full px-2.5 h-6 text-[11px] font-semibold uppercase tracking-wider",
          info.live ? "bg-bad/15 text-bad" : "bg-line text-ink-3")}>
          <span className={cx("size-1.5 rounded-full", info.live ? "bg-bad animate-pulse" : "bg-ink-3")} />{info.live ? "Live" : "Off air"}
        </span>
        <div className="flex-1" />
        <div className="hidden md:block text-[11px] text-ink-3 text-right">
          Clips up to {duration(info.max_clip_s * 1000)}{info.expires_at ? <><br />Link works until {new Date(info.expires_at).toLocaleString([], { dateStyle: "medium", timeStyle: "short" })}</> : null}
        </div>
      </header>

      <main className="grid grid-cols-1 lg:grid-cols-[1fr_340px] xl:grid-cols-[1fr_380px] gap-4 md:gap-6 p-4 md:p-6 max-w-[1600px] mx-auto">
        <section className="space-y-3 min-w-0">
          {(info.archive || !live) && (
            <div className="flex flex-wrap gap-2 items-center">
              <div className="inline-flex rounded-md border border-line p-0.5 text-xs">
                <button onClick={goLive} className={cx("px-3 h-7 rounded", live ? "bg-panel-2 text-ink" : "text-ink-3 hover:text-ink")}>Live window</button>
                <button disabled={!spans.length} onClick={() => { const s = spans[spans.length - 1]; setMark({}); setSource({ from: Math.max(s.start_at, s.end_at - HOUR), to: s.end_at }); }}
                  className={cx("px-3 h-7 rounded", !live ? "bg-panel-2 text-ink" : "text-ink-3 hover:text-ink")}>Earlier footage</button>
              </div>
              {!live && <select className="input h-8 w-auto text-xs" value={`${source.from}`} onChange={(e) => { const from = +e.target.value; const s = spans.find((x) => x.end_at > from)!; setMark({}); setSource({ from, to: Math.min(from + HOUR, s.end_at) }); }}>
                {[source.from, ...[...spans].reverse().flatMap((s) => {
                  const hours: number[] = [];
                  for (let t = s.end_at - HOUR; t > s.start_at - HOUR && hours.length < 48; t -= HOUR) hours.push(Math.max(s.start_at, t));
                  return hours;
                })].filter((v, i, a) => a.indexOf(v) === i).sort((a, b) => b - a).map((t) => (
                  <option key={t} value={t}>{new Date(t).toLocaleString([], { weekday: "short", hour: "2-digit", minute: "2-digit" })}</option>
                ))}
              </select>}
            </div>
          )}

          <div className="relative bg-black rounded-xl overflow-hidden aspect-video ring-1 ring-line max-h-[68vh] mx-auto w-full" style={{ maxWidth: "calc(68vh * 16 / 9)" }}>
            <video ref={video} playsInline muted className="w-full h-full" onPlay={() => setPlaying(true)} onPause={() => setPlaying(false)} onClick={toggle} />
            {(!src || (!pos && live && !info.dvr?.newest_at)) && <div className="absolute inset-0 grid place-items-center text-sm text-ink-3 p-6 text-center">
              {info.live ? "Starting the feed…" : "The feed is off air. Footage appears here as soon as it's live."}</div>}
            {live && pos && (
              <div className="absolute top-3 left-3 rounded bg-black/70 px-2 py-1 text-xs mono">
                {behind < 15000 ? <span className="text-bad font-semibold">● LIVE</span> : <span>{duration(behind)} behind live</span>}
              </div>
            )}
            <div className="absolute top-3 right-3 rounded bg-black/70 px-2 py-1 text-xs mono">{clock(pos)}</div>
          </div>

          <div className="card p-3 space-y-3">
            <div className="relative h-12 rounded-md bg-panel-2 cursor-pointer select-none overflow-hidden" onClick={(e) => {
              const r = e.currentTarget.getBoundingClientRect();
              seekTo(oldest + ((e.clientX - r.left) / r.width) * span);
            }}>
              {clips.filter((c) => c.range_start_at && c.range_end_at && c.range_end_at > oldest && c.range_start_at < newest).map((c) => (
                <div key={c.id} title={c.title || "Clip"} className="absolute bottom-0 h-1.5 bg-live/70 rounded-sm"
                  style={{ left: pct(c.range_start_at!), width: `calc(${pct(c.range_end_at!)} - ${pct(c.range_start_at!)})` }} />
              ))}
              {mark.in && (
                <div className={cx("absolute top-0 bottom-0 border-x-2", tooLong ? "bg-bad/20 border-bad" : "bg-accent/25 border-accent")}
                  style={{ left: pct(mark.in), width: mark.out ? `calc(${pct(mark.out)} - ${pct(mark.in)})` : "2px" }} />
              )}
              {pos && <div className="absolute top-0 bottom-0 w-0.5 bg-white shadow" style={{ left: pct(pos) }} />}
              <div className="absolute inset-x-2 top-1 flex justify-between text-[10px] text-ink-3 mono pointer-events-none">
                <span>{clock(oldest || undefined)}</span><span>{live ? "now" : clock(newest)}</span>
              </div>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <button className="btn" title="Back 5 s (←)" onClick={() => nudge(-5)}><RotateCcw size={14} /> 5</button>
              <button className="btn btn-primary w-12" title="Play / pause (space)" onClick={toggle}>{playing ? <Pause size={16} /> : <Play size={16} />}</button>
              <button className="btn" title="Forward 5 s (→)" onClick={() => nudge(5)}>5 <RotateCw size={14} /></button>
              <button className={cx("btn", live && !!pos && behind < 15000 && "text-bad")} title="Jump to live (L)" onClick={goLive}><Radio size={14} /> Live</button>
              <div className="flex-1" />
              <span className="text-[11px] text-ink-3 hidden lg:inline">Keys: I in · O out · Space play · ← → 5 s · L live · Enter clip</span>
            </div>
          </div>
        </section>

        <aside className="space-y-4 min-w-0">
          <div className="card p-4 space-y-3">
            <div className="font-semibold flex items-center gap-2"><Scissors size={15} /> Make a clip</div>
            <div className="grid grid-cols-2 gap-2">
              <button className="btn h-14 flex-col gap-0" disabled={!pos} onClick={() => setMark({ ...mark, in: pos })}>
                <span className="text-[11px] text-ink-3">In <kbd className="mono">I</kbd></span><span className="mono">{clock(mark.in)}</span></button>
              <button className="btn h-14 flex-col gap-0" disabled={!pos} onClick={() => setMark({ ...mark, out: pos })}>
                <span className="text-[11px] text-ink-3">Out <kbd className="mono">O</kbd></span><span className="mono">{clock(mark.out)}</span></button>
            </div>
            <div className="flex items-center justify-between text-xs">
              <span className={cx(tooLong ? "text-bad" : "text-ink-2")}>
                {len > 0 ? `${secs(len)}${tooLong ? ` · longer than ${duration(info.max_clip_s * 1000)}` : ""}` : mark.in && mark.out ? "Out is before in" : "Mark an in and an out point"}
              </span>
              {(mark.in || mark.out) && <button className="text-ink-3 hover:text-ink inline-flex items-center gap-1" onClick={() => setMark({})}><X size={12} /> Clear</button>}
              {mark.in && <button className="text-accent hover:underline" onClick={() => seekTo(mark.in!)}>Play from in</button>}
            </div>
            <input className="input" placeholder="Title, e.g. Game-winning goal" maxLength={120} value={title}
              onChange={(e) => setTitle(e.target.value)} onKeyDown={(e) => { if (e.key === "Enter") make(); }} />
            {info.allow_precise && <label className="flex items-center gap-2 text-xs text-ink-2">
              <input type="checkbox" checked={precise} onChange={(e) => setPrecise(e.target.checked)} /> Start on the exact frame (slower)</label>}
            <button className="btn btn-primary w-full h-11 text-sm" disabled={!valid || busy} onClick={() => make()}>
              {busy ? <Loader2 size={15} className="animate-spin" /> : <Scissors size={15} />} Clip it{len > 0 && !tooLong ? ` · ${secs(len)}` : ""}</button>
            <div>
              <div className="text-[11px] text-ink-3 mb-1.5">Or grab what just happened (ending at the playhead)</div>
              <div className="grid grid-cols-3 gap-1.5">
                {[15, 30, 60].filter((s) => s <= info.max_clip_s).map((s) => (
                  <button key={s} className="btn" disabled={!pos || busy} onClick={() => grab(s)}>Last {s} s</button>
                ))}
              </div>
            </div>
          </div>

          <div className="card p-4">
            <div className="font-semibold mb-3 flex items-center">Highlights <span className="ml-2 text-xs font-normal text-ink-3">{clips.length || ""}</span></div>
            {!clips.length && <div className="text-xs text-ink-3">Clips you make show up here, ready to download.</div>}
            <div className="grid grid-cols-2 xl:grid-cols-2 gap-2.5 max-h-[60vh] overflow-y-auto">
              {clips.map((c) => <ClipCard key={c.id} deskKey={key} clip={c} onOpen={() => setOpen(c)} />)}
            </div>
          </div>
        </aside>
      </main>
      {open && <ClipView deskKey={key} clip={clips.find((c) => c.id === open.id) ?? open} onClose={() => setOpen(undefined)} onSaved={loadClips} />}
    </div>
  );
}

const fileURL = (key: string, c: Clip, download = false) =>
  `/api/v1/public/desks/${encodeURIComponent(key)}/clips/${c.id}/file${download ? "?download=1" : ""}`;

function ClipCard({ deskKey, clip: c, onOpen }: { deskKey: string; clip: Clip; onOpen: () => void }) {
  const ready = c.status === "ready";
  return (
    <div className="group rounded-lg border border-line overflow-hidden bg-panel-2">
      <button className="relative block w-full aspect-video bg-black" disabled={!ready} onClick={onOpen}>
        {ready ? <video src={`${fileURL(deskKey, c)}#t=0.5`} preload="metadata" muted playsInline className="w-full h-full object-cover pointer-events-none" />
          : c.status === "failed" ? <span className="absolute inset-0 grid place-items-center text-[11px] text-bad p-2">Failed</span>
            : <span className="absolute inset-0 grid place-items-center text-ink-3"><Loader2 size={18} className="animate-spin" /></span>}
        {ready && <span className="absolute inset-0 grid place-items-center opacity-0 group-hover:opacity-100 bg-black/40 transition"><Play size={22} /></span>}
        <span className="absolute bottom-1 right-1 rounded bg-black/75 px-1 text-[10px] mono">{secs(clipLen(c))}</span>
      </button>
      <div className="p-2 flex items-center gap-1">
        <div className="min-w-0 flex-1">
          <div className="text-xs font-medium truncate">{c.title || "Untitled"}</div>
          <div className="text-[10px] text-ink-3 mono">{clock(c.range_start_at ?? c.created_at)}</div>
        </div>
        {ready && <a className="btn btn-ghost btn-sm" title="Download" href={fileURL(deskKey, c, true)}><Download size={13} /></a>}
      </div>
      {c.status === "failed" && c.error && <div className="px-2 pb-2 text-[10px] text-bad break-words">{c.error}</div>}
    </div>
  );
}

function ClipView({ deskKey, clip: c, onClose, onSaved }: { deskKey: string; clip: Clip; onClose: () => void; onSaved: () => void }) {
  const [title, setTitle] = useState(c.title ?? "");
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    const k = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", k);
    return () => window.removeEventListener("keydown", k);
  }, [onClose]);
  const save = async () => {
    try { await call(deskKey, `/clips/${c.id}`, { method: "PATCH", json: { title } }); onSaved(); toast("Renamed"); } catch (e) { toastError(e); }
  };
  const copy = async () => {
    const u = location.origin + fileURL(deskKey, c, true);
    try { await navigator.clipboard.writeText(u); setCopied(true); setTimeout(() => setCopied(false), 1500); } catch { window.prompt("Copy this link", u); }
  };
  return (
    <div className="fixed inset-0 z-50 bg-black/80 grid place-items-center p-0 md:p-6" onClick={onClose}>
      <div className="bg-panel w-full h-full md:h-auto md:max-w-4xl md:rounded-xl overflow-hidden flex flex-col" onClick={(e) => e.stopPropagation()}>
        <video src={fileURL(deskKey, c)} controls autoPlay playsInline className="w-full bg-black aspect-video" />
        <div className="p-4 space-y-3">
          <form className="flex gap-2" onSubmit={(e) => { e.preventDefault(); save(); }}>
            <input className="input flex-1" value={title} maxLength={120} placeholder="Untitled" onChange={(e) => setTitle(e.target.value)} />
            <button className="btn" disabled={title === (c.title ?? "")}>Rename</button>
          </form>
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-xs text-ink-3">{clock(c.range_start_at)} · {secs(clipLen(c))}{c.bytes ? ` · ${(c.bytes / 1048576).toFixed(1)} MB` : ""} · MP4</span>
            <div className="flex-1" />
            <button className="btn" onClick={copy}>{copied ? <Check size={14} /> : <Copy size={14} />} {copied ? "Copied" : "Copy link"}</button>
            <a className="btn btn-primary" href={fileURL(deskKey, c, true)}><Download size={14} /> Download</a>
            <button className="btn" onClick={onClose}>Close</button>
          </div>
        </div>
      </div>
    </div>
  );
}
