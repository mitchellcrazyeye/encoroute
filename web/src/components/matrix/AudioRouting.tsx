// Advanced audio routing: map source channels to output tracks (ARCHITECTURE §3.6).
// Picking whole tracks is free; splitting, merging or gain converts audio only (video stays copied).
import { Plus, Trash2 } from "lucide-react";
import type { AudioMap, AudioTrack, TrackInfo } from "../../api/types";
import { cx } from "../ui";

const chName = (n: number, i: number) => (n === 2 ? ["L", "R"][i] : n === 6 ? ["L", "R", "C", "LFE", "Ls", "Rs"][i] : `${i + 1}`);
const layouts: Record<number, string> = { 1: "mono", 2: "stereo", 6: "5.1" };

export function AudioRouting({ value, onChange, sources, disabled }: {
  value: AudioMap | null; onChange: (m: AudioMap | null) => void; sources: TrackInfo[]; disabled?: boolean;
}) {
  const audio = sources.filter((t) => t.kind === "audio");
  const cols = audio.flatMap((t, ti) => Array.from({ length: t.channels || 2 }, (_, ci) => ({ ti, ci, n: t.channels || 2 })));
  const tracks = value?.tracks ?? [];
  const set = (ts: AudioTrack[]) => onChange(ts.length ? { tracks: ts } : null);
  const upd = (i: number, t: Partial<AudioTrack>) => set(tracks.map((x, j) => (j === i ? { ...x, ...t } : x)));

  if (!audio.length)
    return <div className="text-xs text-ink-3">The input's audio tracks appear here once it is live.</div>;

  const addTrack = () => {
    const used = tracks.length;
    const src = audio[Math.min(used, audio.length - 1)];
    const ti = Math.min(used, audio.length - 1);
    const n = Math.min(src.channels || 2, 2);
    set([...tracks, { name: `Track ${used + 1}`, codec: "copy", channels: Array.from({ length: n }, (_, c) => ({ src_track: ti, src_ch: c })) }]);
  };
  const isWhole = (t: AudioTrack) => {
    const ti = t.channels[0]?.src_track;
    const src = audio[ti];
    return src && t.channels.length === (src.channels || 2) && t.channels.every((c, i) => c.src_track === ti && c.src_ch === i && !c.gain_db);
  };

  return (
    <div className="space-y-3">
      <div className="text-[11.5px] text-ink-3 leading-snug">
        Each output track takes its channels from any source channel. Picking a whole source track as-is costs nothing;
        splitting, merging or changing gain converts audio only. Video is never encoded by audio routing.
      </div>
      {tracks.map((t, i) => (
        <div key={i} className="rounded-md border border-line-2 bg-[#0c0f15]">
          <div className="flex items-center gap-2 px-2.5 py-1.5 border-b border-line">
            <input className="input h-7 flex-1" value={t.name ?? ""} disabled={disabled} onChange={(e) => upd(i, { name: e.target.value })} placeholder={`Track ${i + 1}`} />
            <select className="input h-7 w-24" value={t.codec || "copy"} disabled={disabled} onChange={(e) => upd(i, { codec: e.target.value })}>
              {["copy", "aac", "opus", "mp3", "ac3"].map((c) => <option key={c} value={c}>{c === "copy" ? "Keep codec" : c.toUpperCase()}</option>)}
            </select>
            <select className="input h-7 w-20" value={t.channels.length} disabled={disabled}
              onChange={(e) => {
                const n = +e.target.value;
                const ch = Array.from({ length: n }, (_, c) => t.channels[c] ?? { src_track: t.channels[0]?.src_track ?? 0, src_ch: c % (audio[t.channels[0]?.src_track ?? 0]?.channels || 2) });
                upd(i, { channels: ch, layout: layouts[n] });
              }}>
              {[1, 2, 6].map((n) => <option key={n} value={n}>{layouts[n]}</option>)}
            </select>
            <span className={cx("chip", isWhole(t) && (t.codec ?? "copy") === "copy" ? "bg-live/10 text-live" : "bg-audio/15 text-audio")}>
              {isWhole(t) && (t.codec ?? "copy") === "copy" ? "Free" : "Converts"}
            </span>
            {!disabled && <button className="btn btn-ghost btn-sm" onClick={() => set(tracks.filter((_, j) => j !== i))}><Trash2 size={13} /></button>}
          </div>
          <div className="overflow-x-auto p-2">
            <table className="text-[11px] mono">
              <thead>
                <tr>
                  <th />
                  {audio.map((a, ti) => (
                    <th key={ti} colSpan={a.channels || 2} className="px-1 pb-1 text-ink-3 font-normal text-center border-b border-line">Src {ti + 1} · {a.codec}</th>
                  ))}
                  <th className="px-2 text-ink-3 font-normal">Gain</th>
                </tr>
                <tr>
                  <th />
                  {cols.map((c) => <th key={`${c.ti}.${c.ci}`} className="w-7 text-ink-3 font-normal py-0.5">{chName(c.n, c.ci)}</th>)}
                  <th />
                </tr>
              </thead>
              <tbody>
                {t.channels.map((ch, oi) => (
                  <tr key={oi}>
                    <td className="pr-2 text-ink-2 whitespace-nowrap">Out {chName(t.channels.length, oi)}</td>
                    {cols.map((c) => {
                      const on = ch.src_track === c.ti && ch.src_ch === c.ci;
                      return (
                        <td key={`${c.ti}.${c.ci}`} className="p-0.5">
                          <button type="button" disabled={disabled} aria-pressed={on}
                            title={`Out ${chName(t.channels.length, oi)} ← source ${c.ti + 1} ch ${chName(c.n, c.ci)}`}
                            onClick={() => upd(i, { channels: t.channels.map((x, j) => (j === oi ? { ...x, src_track: c.ti, src_ch: c.ci } : x)) })}
                            className={cx("h-6 w-6 rounded border transition-colors", on ? "bg-audio border-audio" : "border-line-2 hover:border-audio/60 bg-panel-2")} />
                        </td>
                      );
                    })}
                    <td className="pl-2">
                      <input type="number" step={0.5} min={-60} max={20} disabled={disabled} className="input h-6 w-16 px-1.5 text-[11px]"
                        value={ch.gain_db ?? 0} onChange={(e) => upd(i, { channels: t.channels.map((x, j) => (j === oi ? { ...x, gain_db: +e.target.value || undefined } : x)) })} />
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      ))}
      {!disabled && (
        <div className="flex gap-2">
          <button className="btn btn-sm" onClick={addTrack}><Plus size={12} /> Output track</button>
          {tracks.length > 0 && <button className="btn btn-sm btn-ghost" onClick={() => onChange(null)}>Clear (all tracks as-is)</button>}
        </div>
      )}
    </div>
  );
}
