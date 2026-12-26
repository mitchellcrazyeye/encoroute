import { useRef, useState } from "react";
import { Image, Pencil, Plus, SlidersHorizontal, Trash2, Upload } from "lucide-react";
import { api, del, get, patch, post } from "../api/client";
import type { List, Profile, Rendition, Slate } from "../api/types";
import { useAuth } from "../lib/auth";
import { kbps } from "../lib/format";
import { Badge, Empty, ErrorNote, Field, Modal, PageHeader, Toggle, toast, toastError, useAsync } from "../components/ui";

const blank: Rendition = { name: "720p", video_codec: "h264", width: 1280, height: 720, bitrate: 3_000_000, gop_seconds: 2, rate_control: "cbr", b_frames: 0 };
const ladders: Record<string, Rendition[]> = {
  "720p single": [{ ...blank }],
  "Web ladder (1080/720/480)": [
    { ...blank, name: "1080p", width: 1920, height: 1080, bitrate: 5_000_000 },
    { ...blank }, { ...blank, name: "480p", width: 854, height: 480, bitrate: 1_200_000 }],
  "Source + 360p mobile": [{ name: "source", video_codec: "copy" }, { ...blank, name: "360p", width: 640, height: 360, bitrate: 700_000 }],
};

function ProfileDialog({ p, caps, onClose, onSaved }: { p?: Profile; caps?: { hw: string[] }; onClose: () => void; onSaved: () => void }) {
  const [f, setF] = useState<Omit<Profile, "id">>(p ?? { name: "", hw_accel: "auto", audio_codec: "aac", audio_bitrate: 128000, loudnorm: false, renditions: [{ ...blank }] });
  const [err, setErr] = useState<unknown>();
  const setR = (i: number, r: Partial<Rendition>) => setF({ ...f, renditions: f.renditions.map((x, j) => (j === i ? { ...x, ...r } : x)) });
  const save = async () => {
    const body = { ...f, renditions: f.renditions.map(({ id: _id, ...r }) => r) };
    delete (body as Record<string, unknown>).id; delete (body as Record<string, unknown>).created_at; delete (body as Record<string, unknown>).updated_at;
    try {
      if (p) await patch(`profiles/${p.id}`, body); else await post("profiles", body);
      onSaved(); onClose();
    } catch (e) { setErr(e); }
  };
  return (
    <Modal wide title={p ? `Edit ${p.name}` : "New transcode profile"} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" onClick={save}>Save</button></>}>
      <div className="rounded-md border border-encode/30 bg-encode/8 px-3 py-2 text-xs text-ink-2">
        A profile is the only thing that makes Encoroute encode video. It runs one shared ffmpeg per route, only while an output or viewer uses it.
      </div>
      <div className="grid grid-cols-[1fr_180px] gap-3">
        <Field label="Name"><input className="input" autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
        <Field label="Hardware" hint={caps?.hw.length ? `Detected: ${caps.hw.join(", ")}` : "No GPU encoder detected; auto uses libx264."}>
          <select className="input" value={f.hw_accel} onChange={(e) => setF({ ...f, hw_accel: e.target.value })}>
            {["auto", "none", "nvenc", "qsv", "vaapi"].map((h) => <option key={h} value={h}>{h === "none" ? "CPU only" : h}</option>)}</select></Field>
      </div>
      {!p && <div className="flex flex-wrap gap-1.5"><span className="text-xs text-ink-3 self-center mr-1">Start from:</span>
        {Object.entries(ladders).map(([n, rs]) => <button key={n} className="btn btn-sm" onClick={() => setF({ ...f, name: f.name || n, renditions: rs.map((r) => ({ ...r })) })}>{n}</button>)}</div>}
      <div>
        <span className="label">Renditions</span>
        <div className="space-y-2 overflow-x-auto pb-1">
          {f.renditions.map((r, i) => (
            <div key={i} className="grid grid-cols-[90px_90px_70px_70px_80px_90px_70px_32px] gap-1.5 items-end">
              <Field label="Name"><input className="input" value={r.name} onChange={(e) => setR(i, { name: e.target.value })} /></Field>
              <Field label="Codec"><select className="input" value={r.video_codec} onChange={(e) => setR(i, { video_codec: e.target.value as Rendition["video_codec"] })}>
                <option value="h264">H.264</option><option value="h265">H.265</option><option value="copy">Copy</option></select></Field>
              {r.video_codec === "copy" ? <div className="col-span-5 text-xs text-ink-3 pb-2">Source video passed through unchanged.</div> : <>
                <Field label="Width"><input className="input" type="number" value={r.width ?? ""} onChange={(e) => setR(i, { width: +e.target.value || undefined })} /></Field>
                <Field label="Height"><input className="input" type="number" value={r.height ?? ""} onChange={(e) => setR(i, { height: +e.target.value || undefined })} /></Field>
                <Field label="FPS"><input className="input" value={r.fps ?? ""} placeholder="source" onChange={(e) => setR(i, { fps: e.target.value || undefined })} /></Field>
                <Field label="kb/s"><input className="input" type="number" value={(r.bitrate ?? 0) / 1000 || ""} onChange={(e) => setR(i, { bitrate: +e.target.value * 1000 })} /></Field>
                <Field label="GOP s"><input className="input" type="number" step={0.5} value={r.gop_seconds ?? 2} onChange={(e) => setR(i, { gop_seconds: +e.target.value })} /></Field>
              </>}
              <button className="btn btn-ghost btn-sm h-8" disabled={f.renditions.length < 2} onClick={() => setF({ ...f, renditions: f.renditions.filter((_, j) => j !== i) })}><Trash2 size={13} /></button>
            </div>
          ))}
        </div>
        <button className="btn btn-sm mt-2" onClick={() => setF({ ...f, renditions: [...f.renditions, { ...blank, name: `r${f.renditions.length + 1}` }] })}><Plus size={12} /> Rendition</button>
      </div>
      <div className="grid grid-cols-3 gap-3">
        <Field label="Audio"><select className="input" value={f.audio_codec ?? "copy"} onChange={(e) => setF({ ...f, audio_codec: e.target.value })}>
          {["copy", "aac", "opus", "mp3", "ac3"].map((c) => <option key={c} value={c}>{c === "copy" ? "Copy" : c.toUpperCase()}</option>)}</select></Field>
        <Field label="Audio kb/s"><input className="input" type="number" disabled={f.audio_codec === "copy"} value={(f.audio_bitrate ?? 0) / 1000 || ""} onChange={(e) => setF({ ...f, audio_bitrate: +e.target.value * 1000 })} /></Field>
        <div className="pt-5"><Toggle checked={!!f.loudnorm} onChange={(v) => setF({ ...f, loudnorm: v })} label="Loudness normalise" hint="EBU R128, −23 LUFS" /></div>
      </div>
      <ErrorNote error={err} />
    </Modal>
  );
}

function SlateUpload({ onClose, onSaved }: { onClose: () => void; onSaved: () => void }) {
  const file = useRef<HTMLInputElement>(null);
  const [name, setName] = useState("");
  const [audio, setAudio] = useState("silence");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>();
  const upload = async () => {
    const f = file.current?.files?.[0];
    if (!f) return setErr("Choose a file");
    const fd = new FormData();
    fd.set("name", name || f.name.replace(/\.[^.]+$/, ""));
    fd.set("audio", audio);
    fd.set("file", f);
    setBusy(true);
    try { await api("slates", { method: "POST", body: fd }); onSaved(); onClose(); } catch (e) { setErr(e); } finally { setBusy(false); }
  };
  return (
    <Modal title="Upload a slate" onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" disabled={busy} onClick={upload}>{busy ? "Uploading…" : "Upload"}</button></>}>
      <p className="text-ink-2 text-xs">A PNG/JPEG still or a short MP4/MOV loop (≤ 200 MB). It is prepared once, in each input's exact format, the first time that input goes live, so failover never encodes.</p>
      <Field label="File"><input ref={file} type="file" accept="image/png,image/jpeg,video/mp4,video/quicktime" className="input pt-1" /></Field>
      <Field label="Name"><input className="input" value={name} onChange={(e) => setName(e.target.value)} placeholder="Technical difficulties" /></Field>
      <Field label="Audio while on the slate"><select className="input" value={audio} onChange={(e) => setAudio(e.target.value)}>
        <option value="silence">Silence</option><option value="tone">1 kHz tone</option></select></Field>
      <ErrorNote error={err} />
    </Modal>
  );
}

export default function Profiles() {
  const { can } = useAuth();
  const write = can("profiles:write");
  const profiles = useAsync(() => get<List<Profile>>("profiles").then((r) => r.data));
  const slates = useAsync(() => get<List<Slate>>("slates").then((r) => r.data));
  const caps = useAsync(() => get<{ hardware?: string[]; hw?: string[] }>("system/capabilities").catch(() => ({} as { hardware?: string[] })));
  const [dlg, setDlg] = useState<{ kind: "profile"; p?: Profile } | { kind: "slate" } | null>(null);
  const hw = (caps.data as { hardware?: string[] } | undefined)?.hardware ?? [];
  return (
    <div>
      <PageHeader title="Transcoding & slates" sub="Profiles encode video for the routes they are attached to. Slates cover outages without encoding live."
        actions={write && <>
          <button className="btn" onClick={() => setDlg({ kind: "slate" })}><Upload size={14} /> Slate</button>
          <button className="btn btn-primary" onClick={() => setDlg({ kind: "profile" })}><Plus size={14} /> Profile</button>
        </>} />
      <ErrorNote error={profiles.error} />
      <h2 className="px-4 md:px-6 pt-5 pb-2 text-[11px] font-semibold uppercase tracking-wider text-ink-2">Transcode profiles</h2>
      {profiles.data?.length ? (
        <table className="table">
          <thead><tr><th>Profile</th><th>Renditions</th><th>Audio</th><th>Hardware</th><th /></tr></thead>
          <tbody>
            {profiles.data.map((p) => (
              <tr key={p.id}>
                <td className="font-medium">{p.name}</td>
                <td><div className="flex flex-wrap gap-1">{p.renditions.map((r) => (
                  <span key={r.name} className="chip bg-encode/10 text-encode normal-case" title={r.video_codec === "copy" ? "copy" : `${r.video_codec} ${r.width}×${r.height} ${kbps((r.bitrate ?? 0) / 1000)}`}>
                    {r.name}{r.video_codec === "copy" ? " (copy)" : ` · ${kbps((r.bitrate ?? 0) / 1000)}`}</span>))}</div></td>
                <td className="text-ink-2">{!p.audio_codec || p.audio_codec === "copy" ? "copy" : `${p.audio_codec.toUpperCase()} ${kbps((p.audio_bitrate ?? 0) / 1000)}`}{p.loudnorm && " · R128"}</td>
                <td className="text-ink-2">{p.hw_accel}</td>
                <td className="text-right whitespace-nowrap">{write && <>
                  <button className="btn btn-ghost btn-sm" onClick={() => setDlg({ kind: "profile", p })}><Pencil size={13} /></button>
                  <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm(`Delete profile "${p.name}"?`)) { await del(`profiles/${p.id}`).catch(toastError); profiles.reload(); } }}><Trash2 size={13} /></button>
                </>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty icon={<SlidersHorizontal size={28} />} title="No transcode profiles">Everything is passthrough. Add a profile only for routes that truly need a different resolution, bitrate or codec.</Empty>}
      <h2 className="px-4 md:px-6 pt-8 pb-2 text-[11px] font-semibold uppercase tracking-wider text-ink-2">Failover slates</h2>
      <div className="px-4 md:px-6 pb-8 grid grid-cols-[repeat(auto-fill,minmax(240px,1fr))] gap-3">
        {slates.data?.map((s) => (
          <div key={s.id} className="card p-3 flex items-start gap-3">
            <div className="h-12 w-20 rounded bg-panel-2 grid place-items-center text-ink-3 shrink-0"><Image size={18} /></div>
            <div className="min-w-0 flex-1">
              <div className="font-medium truncate">{s.name}</div>
              <div className="text-[11px] text-ink-3">{s.kind} · {s.audio}{s.duration_ms ? ` · ${(s.duration_ms / 1000).toFixed(0)} s` : ""}</div>
              <div className="mt-1 flex gap-1">{s.is_builtin && <Badge tone="accent">built-in</Badge>}{!!s.conformed?.length && <Badge tone="live">{s.conformed.length} format(s) ready</Badge>}</div>
            </div>
            {write && !s.is_builtin && <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm(`Delete slate "${s.name}"?`)) { await del(`slates/${s.id}`).then(() => toast("Slate deleted")).catch(toastError); slates.reload(); } }}><Trash2 size={13} /></button>}
          </div>
        ))}
      </div>
      {dlg?.kind === "profile" && <ProfileDialog p={dlg.p} caps={{ hw }} onClose={() => setDlg(null)} onSaved={profiles.reload} />}
      {dlg?.kind === "slate" && <SlateUpload onClose={() => setDlg(null)} onSaved={slates.reload} />}
    </div>
  );
}
