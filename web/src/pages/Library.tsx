import { useEffect, useRef, useState } from "react";
import { Download, Film, Music, Pencil, Play, Trash2, Upload as UploadIcon, X } from "lucide-react";
import { del, get, patch } from "../api/client";
import type { MediaItem } from "../api/types";
import { useAuth } from "../lib/auth";
import { bytes, mmss } from "../lib/format";
import { LEVELS, MEDIA_ACCEPT, mediaSummary, prepNote, uploadFiles, type Level, type Upload } from "../lib/media";
import { Badge, Empty, ErrorNote, PageHeader, cx, toastError, useAsync } from "../components/ui";

type LibraryList = { data: MediaItem[]; bytes: number; disk_free?: number };

/** Upload controls: a drop zone, file picker and audio level. */
export function UploadZone({ onUploaded, compact }: { onUploaded: (items: MediaItem[]) => void; compact?: boolean }) {
  const [level, setLevel] = useState<Level>("original");
  const [ups, setUps] = useState<Upload[]>([]);
  const [over, setOver] = useState(false);
  const pick = useRef<HTMLInputElement>(null);
  const send = async (files: File[]) => {
    if (!files.length) return;
    onUploaded(await uploadFiles(files, level, setUps));
  };
  return (
    <div>
      <div onDragOver={(e) => { e.preventDefault(); setOver(true); }} onDragLeave={() => setOver(false)}
        onDrop={(e) => { e.preventDefault(); setOver(false); send([...e.dataTransfer.files]); }}
        className={cx("rounded-lg border border-dashed flex items-center gap-3 flex-wrap", compact ? "px-3 py-2.5" : "px-4 py-5",
          over ? "border-accent bg-accent/5" : "border-line")}>
        <UploadIcon size={compact ? 15 : 18} className="text-ink-3" />
        <div className="text-[13px] text-ink-2 flex-1 min-w-[180px]">
          Drop video or audio files here, or{" "}
          <button className="text-accent hover:underline" onClick={() => pick.current?.click()}>choose files</button>
          {!compact && <div className="text-xs text-ink-3 mt-0.5">MP4, MOV, MKV, WebM, MP3, M4A, WAV, FLAC… up to 4 GB each.</div>}
        </div>
        <label className="text-xs text-ink-3 flex items-center gap-2">
          Audio
          <select className="input h-7 py-0 text-xs w-auto" value={level} onChange={(e) => setLevel(e.target.value as Level)}
            title={LEVELS.find((l) => l.value === level)?.hint}>
            {LEVELS.map((l) => <option key={l.value} value={l.value}>{l.label}</option>)}
          </select>
        </label>
        <input ref={pick} type="file" multiple accept={MEDIA_ACCEPT} className="hidden"
          onChange={(e) => { send([...(e.target.files ?? [])]); e.target.value = ""; }} />
      </div>
      {ups.map((u) => (
        <div key={u.key} className="mt-1.5 text-xs flex items-center gap-2">
          <span className="truncate flex-1 text-ink-2">{u.name}</span>
          {u.error ? <span className="text-bad">{u.error}</span> : <>
            <div className="w-32 h-1.5 rounded bg-bg-2 overflow-hidden"><div className="h-full bg-accent" style={{ width: `${u.progress * 100}%` }} /></div>
            <span className="mono text-ink-3 w-10 text-right">{Math.round(u.progress * 100)}%</span>
          </>}
        </div>
      ))}
    </div>
  );
}

function Status({ m }: { m: MediaItem }) {
  if (m.status === "processing") {
    return <span className="text-xs text-warn">Preparing{m.progress !== undefined ? ` ${Math.round(m.progress * 100)}%` : "…"}</span>;
  }
  if (m.status === "failed") return <span className="text-xs text-bad" title={m.error}>Failed: {m.error}</span>;
  const note = prepNote(m);
  return <span className={cx("text-xs", note.startsWith("copied") ? "text-live" : "text-ink-3")}>{note}</span>;
}

export default function Library() {
  const { can } = useAuth();
  const write = can("inputs:write");
  const list = useAsync(() => get<LibraryList>("media"));
  const [playing, setPlaying] = useState<string | null>(null);
  const busy = list.data?.data.some((m) => m.status === "processing");
  useEffect(() => {
    if (!busy) return;
    const t = setInterval(list.reload, 1500);
    return () => clearInterval(t);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [busy]);
  const rename = async (m: MediaItem) => {
    const name = prompt("Name", m.name)?.trim();
    if (!name || name === m.name) return;
    await patch(`media/${m.id}`, { name }).catch(toastError);
    list.reload();
  };
  const remove = async (m: MediaItem) => {
    if (!confirm(`Delete "${m.name}" from the library? The file is removed from the server.`)) return;
    await del(`media/${m.id}`).catch(toastError);
    list.reload();
  };
  const items = list.data?.data ?? [];
  return (
    <div>
      <PageHeader title="Media library"
        sub={<>Video and audio files for file inputs: music under a silent camera, a holding loop, a playlist. Each file is prepared once
          when it's uploaded (copied when its codecs already fit, converted once otherwise), so playing it never encodes.</>} />
      <div className="p-4 md:p-6 space-y-3">
      {write && <div className="mb-4"><UploadZone onUploaded={() => list.reload()} /></div>}
      <ErrorNote error={list.error} />
      {list.data && <div className="text-xs text-ink-3 mb-2">
        {items.length} file{items.length === 1 ? "" : "s"} · {bytes(list.data.bytes)}
        {list.data.disk_free !== undefined && <> · {bytes(list.data.disk_free)} free on the server</>}
      </div>}
      {items.length ? (
        <table className="table">
          <thead><tr><th className="w-16" /><th>Name</th><th>Length</th><th>Format</th><th>Preparation</th><th>Used by</th><th /></tr></thead>
          <tbody>
            {items.map((m) => (
              <tr key={m.id} className="align-middle">
                <td>
                  <button className="relative w-14 h-9 rounded bg-bg-2 overflow-hidden grid place-items-center text-ink-3 group"
                    disabled={!m.file_url} onClick={() => setPlaying(playing === m.id ? null : m.id)} title="Preview">
                    {m.thumb_url ? <img src={m.thumb_url} className="w-full h-full object-cover" alt="" />
                      : m.kind === "audio" ? <Music size={16} /> : <Film size={16} />}
                    {m.file_url && <span className="absolute inset-0 grid place-items-center bg-black/40 opacity-0 group-hover:opacity-100"><Play size={14} className="text-white" /></span>}
                  </button>
                </td>
                <td>
                  <div className="font-medium">{m.name}</div>
                  <div className="text-xs text-ink-3 truncate max-w-[280px]" title={m.original_name}>{m.original_name}</div>
                  {playing === m.id && m.file_url && (
                    <div className="mt-2 flex items-start gap-2">
                      {m.kind === "video"
                        ? <video src={m.file_url} controls autoPlay className="w-80 rounded bg-black" />
                        : <audio src={m.file_url} controls autoPlay className="w-80" />}
                      <button className="btn btn-ghost btn-sm" onClick={() => setPlaying(null)}><X size={13} /></button>
                    </div>
                  )}
                </td>
                <td className="mono text-xs">{m.duration_ms ? mmss(m.duration_ms) : "—"}</td>
                <td className="text-xs text-ink-2">
                  <div className="flex items-center gap-1.5">{m.kind === "audio" ? <Badge>audio</Badge> : <Badge tone="accent">video</Badge>}
                    <span>{mediaSummary(m)}</span></div>
                  <div className="text-ink-3 mt-0.5">{m.bytes ? bytes(m.bytes) : bytes(m.original_bytes)}
                    {m.level !== "original" && ` · ${LEVELS.find((l) => l.value === m.level)?.label.toLowerCase()}`}</div>
                </td>
                <td><Status m={m} /></td>
                <td className="text-xs text-ink-2">{m.used_by.length ? m.used_by.map((u) => u.name).join(", ") : <span className="text-ink-3">—</span>}</td>
                <td className="text-right whitespace-nowrap">
                  {m.file_url && <a className="btn btn-ghost btn-sm" href={`${m.file_url}&download=1`} title="Download"><Download size={13} /></a>}
                  {write && <>
                    <button className="btn btn-ghost btn-sm" onClick={() => rename(m)} title="Rename"><Pencil size={13} /></button>
                    <button className="btn btn-ghost btn-sm" onClick={() => remove(m)} disabled={m.used_by.length > 0}
                      title={m.used_by.length ? "Remove it from its playlists first" : "Delete"}><Trash2 size={13} /></button>
                  </>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : !list.loading && <Empty icon={<Music size={28} />} title="No media yet">Upload a song or a clip, then add a file input on the matrix to play it.</Empty>}
      </div>
    </div>
  );
}
