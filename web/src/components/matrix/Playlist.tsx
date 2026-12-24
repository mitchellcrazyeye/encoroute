import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { ArrowDown, ArrowUp, Film, Music, RotateCcw, SkipForward, X } from "lucide-react";
import { get, patch, post } from "../../api/client";
import type { Input, MediaItem, MediaOptions, PlayStatus } from "../../api/types";
import { mmss } from "../../lib/format";
import { Field, Section, Toggle, toast, toastError, useAsync } from "../ui";
import { UploadZone } from "../../pages/Library";

export const defaultMediaOptions: MediaOptions = { items: [], start: "restart", at_end: "loop", shuffle: false };

/** The library, refreshed while files are being prepared. */
export function useLibrary() {
  const lib = useAsync(() => get<{ data: MediaItem[] }>("media").then((r) => r.data));
  const busy = lib.data?.some((m) => m.status === "processing");
  useEffect(() => {
    if (!busy) return;
    const t = setInterval(lib.reload, 1500);
    return () => clearInterval(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [busy]);
  return lib;
}

/** Ordered list of library files, with add, reorder, remove and upload. */
export function PlaylistEditor({ items, onChange, disabled }: { items: string[]; onChange: (items: string[]) => void; disabled?: boolean }) {
  const lib = useLibrary();
  const byId = new Map((lib.data ?? []).map((m) => [m.id, m]));
  const usable = (lib.data ?? []).filter((m) => m.status !== "failed");
  const move = (i: number, d: number) => {
    const next = [...items];
    [next[i], next[i + d]] = [next[i + d], next[i]];
    onChange(next);
  };
  const picked = items.map((id) => byId.get(id));
  const total = picked.reduce((s, m) => s + (m?.duration_ms ?? 0), 0);
  const kinds = new Set(picked.filter(Boolean).map((m) => m!.kind));
  return (
    <div className="space-y-2">
      {items.length > 0 && (
        <div className="rounded-md border border-line divide-y divide-line">
          {items.map((id, i) => {
            const m = byId.get(id);
            return (
              <div key={`${id}-${i}`} className="flex items-center gap-2 px-2.5 py-1.5 text-[13px]">
                <span className="mono text-[11px] text-ink-3 w-4 text-right">{i + 1}</span>
                {m?.kind === "audio" ? <Music size={13} className="text-ink-3" /> : <Film size={13} className="text-ink-3" />}
                <span className="flex-1 truncate">{m?.name ?? <span className="text-bad">missing file</span>}</span>
                {m?.status === "processing" && <span className="text-[11px] text-warn">preparing{m.progress !== undefined ? ` ${Math.round(m.progress * 100)}%` : ""}</span>}
                {m?.status === "failed" && <span className="text-[11px] text-bad">failed</span>}
                <span className="mono text-[11px] text-ink-3">{m?.duration_ms ? mmss(m.duration_ms) : ""}</span>
                {!disabled && <>
                  <button className="btn btn-ghost btn-sm px-1" disabled={i === 0} onClick={() => move(i, -1)} title="Move up"><ArrowUp size={12} /></button>
                  <button className="btn btn-ghost btn-sm px-1" disabled={i === items.length - 1} onClick={() => move(i, 1)} title="Move down"><ArrowDown size={12} /></button>
                  <button className="btn btn-ghost btn-sm px-1" onClick={() => onChange(items.filter((_, j) => j !== i))} title="Remove"><X size={12} /></button>
                </>}
              </div>
            );
          })}
          <div className="px-2.5 py-1.5 text-[11px] text-ink-3 flex justify-between">
            <span>{items.length} file{items.length === 1 ? "" : "s"}</span><span className="mono">{mmss(total)} in all</span>
          </div>
        </div>
      )}
      {kinds.size > 1 && (
        <div className="text-[11px] text-warn">This mixes audio-only and video files: outputs reconnect briefly each time it changes between them.</div>
      )}
      {!disabled && <>
        <select className="input" value="" onChange={(e) => e.target.value && onChange([...items, e.target.value])}>
          <option value="">{usable.length ? "Add a file from the library…" : "The library is empty: upload below"}</option>
          {usable.map((m) => (
            <option key={m.id} value={m.id}>
              {m.kind === "audio" ? "♪ " : "▶ "}{m.name}{m.duration_ms ? ` (${mmss(m.duration_ms)})` : ""}{m.status === "processing" ? " — preparing" : ""}
            </option>
          ))}
        </select>
        <UploadZone compact onUploaded={(up) => { lib.reload(); if (up.length) onChange([...items, ...up.map((m) => m.id)]); }} />
        <div className="text-[11px] text-ink-3">Uploads land in the <Link to="/library" className="text-accent hover:underline">media library</Link>, ready for other inputs too.</div>
      </>}
    </div>
  );
}

/** Start, end and shuffle settings for a file input. */
export function PlaybackOptions({ value, onChange }: { value: MediaOptions; onChange: (v: MediaOptions) => void }) {
  return (
    <div className="space-y-3">
      <div className="grid grid-cols-2 gap-3">
        <Field label="When it starts" hint={{
          restart: "From the first file each time something needs it, such as when failover switches to it.",
          resume: "Carries on where it stopped last time.",
          live: "As if it never stopped: picks up where the clock says it should be.",
        }[value.start]}>
          <select className="input" value={value.start} onChange={(e) => onChange({ ...value, start: e.target.value as MediaOptions["start"] })}>
            <option value="restart">Play from the top</option>
            <option value="resume">Resume</option>
            <option value="live">Always running</option>
          </select>
        </Field>
        <Field label="At the end" hint={value.at_end === "stop" ? "Goes off air after the last file: a backup or slate takes over, or the stream ends." : "Starts the playlist again."}>
          <select className="input" value={value.at_end} onChange={(e) => onChange({ ...value, at_end: e.target.value as MediaOptions["at_end"] })}>
            <option value="loop">Loop</option>
            <option value="stop">Stop</option>
          </select>
        </Field>
      </div>
      {value.start !== "live" && <Toggle checked={value.shuffle} onChange={(v) => onChange({ ...value, shuffle: v })} label="Shuffle" hint="A new order every time round." />}
    </div>
  );
}

/** Now playing, transport and playlist editing for a file input's panel. */
export function PlaylistSection({ input, playing, write, onSaved }: {
  input: Input; playing?: PlayStatus; write: boolean; onSaved: () => void;
}) {
  const saved = { ...defaultMediaOptions, ...input.media_options };
  const [opts, setOpts] = useState<MediaOptions>(saved);
  useEffect(() => setOpts({ ...defaultMediaOptions, ...input.media_options }), [input.id, input.updated_at]); // eslint-disable-line react-hooks/exhaustive-deps
  const dirty = JSON.stringify(opts) !== JSON.stringify(saved);
  // Tick the position between status updates.
  const [now, setNow] = useState(Date.now());
  const [at, setAt] = useState(Date.now());
  useEffect(() => setAt(Date.now()), [playing?.position_ms, playing?.media_id]);
  useEffect(() => {
    if (playing?.state !== "playing") return;
    const t = setInterval(() => setNow(Date.now()), 500);
    return () => clearInterval(t);
  }, [playing?.state]);
  const pos = playing ? Math.min(playing.duration_ms, playing.position_ms + (playing.state === "playing" ? Math.max(0, now - at) : 0)) : 0;
  const control = async (command: "next" | "restart") => {
    try { await post(`inputs/${input.id}/playlist`, { command }); } catch (e) { toastError(e); }
  };
  const save = async () => {
    try { await patch(`inputs/${input.id}`, { media_options: opts }); toast("Playlist saved"); onSaved(); } catch (e) { toastError(e); }
  };
  const active = playing && (playing.state === "playing" || playing.state === "finished");
  return (
    <Section title="Playlist" right={playing?.state === "playing" && playing.count > 1
      ? <span className="text-[11px] text-ink-3">{Math.min(playing.index + 1, playing.count)} of {playing.count}</span> : undefined}>
      <div className="rounded-md bg-panel-2/60 px-3 py-2.5 space-y-2">
        {playing?.state === "playing" ? <>
          <div className="flex items-center gap-2 text-[13px]">
            <span className="text-[10px] uppercase tracking-wider text-live">Now playing</span>
            <span className="flex-1 truncate font-medium">{playing.name}</span>
            <span className="mono text-[11px] text-ink-3">{mmss(pos)} / {mmss(playing.duration_ms)}</span>
          </div>
          <div className="h-1 rounded bg-bg-2 overflow-hidden"><div className="h-full bg-live" style={{ width: `${playing.duration_ms ? (pos / playing.duration_ms) * 100 : 0}%` }} /></div>
        </> : (
          <div className="text-xs text-ink-2">
            {playing?.state === "finished" ? "Finished: the playlist reached its end and stopped."
              : playing?.state === "waiting" ? <span className="text-warn">{playing.error}</span>
              : "Not playing. It plays while something uses it: an output on its route, failover, or another route taking its audio."}
          </div>
        )}
        {playing?.error && playing.state === "playing" && <div className="text-[11px] text-bad">{playing.error}</div>}
        {write && (
          <div className="flex gap-2">
            <button className="btn btn-sm" disabled={!active} onClick={() => control("restart")}><RotateCcw size={12} /> From the top</button>
            <button className="btn btn-sm" disabled={!active} onClick={() => control("next")}><SkipForward size={12} /> Next</button>
          </div>
        )}
      </div>
      <PlaylistEditor items={opts.items} onChange={(items) => setOpts({ ...opts, items })} disabled={!write} />
      {write && <PlaybackOptions value={opts} onChange={setOpts} />}
      {write && dirty && (
        <div className="flex justify-end gap-2">
          <button className="btn btn-sm" onClick={() => setOpts(saved)}>Reset</button>
          <button className="btn btn-sm btn-primary" disabled={!opts.items.length} onClick={save}>Save playlist</button>
        </div>
      )}
    </Section>
  );
}
