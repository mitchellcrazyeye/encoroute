import { useState } from "react";
import { Check, Copy, Download, Link2, Play, Plus, Trash2, Users } from "lucide-react";
import { del, download, get, patch, post } from "../api/client";
import type { Clip, ClipDesk, List } from "../api/types";
import { useAuth } from "../lib/auth";
import { bytes, dateTime, duration } from "../lib/format";
import { Badge, Field, Modal, Toggle, cx, toast, toastError, useAsync, usePoll } from "./ui";

const clipLen = (c: Clip) => c.range_start_at && c.range_end_at ? c.range_end_at - c.range_start_at : c.seconds * 1000;
const tone = (s: Clip["status"]) => s === "ready" ? "live" : s === "failed" ? "bad" : "warn";

/** Clips of one input made since `since` (the live session), newest first, with preview and download. */
export function SessionClips({ inputId, since, live }: { inputId: string; since: number; live: boolean }) {
  const { can } = useAuth();
  const clips = usePoll(() => get<List<Clip>>(`clips?input_id=${inputId}&limit=100`).then((r) => r.data), 4000, [inputId]);
  const [preview, setPreview] = useState<{ clip: Clip; url: string }>();
  const [editing, setEditing] = useState<{ id: string; title: string }>();
  const list = (clips.data ?? []).filter((c) => c.created_at >= since);

  const open = async (c: Clip) => {
    try {
      const { url } = await get<{ url: string }>(`clips/${c.id}/download?link=1`);
      setPreview({ clip: c, url });
    } catch (e) { toastError(e); }
  };
  const rename = async () => {
    if (!editing) return;
    try { await patch(`clips/${editing.id}`, { title: editing.title }); setEditing(undefined); clips.reload(); } catch (e) { toastError(e); }
  };

  return (
    <div className="card p-4 space-y-2">
      <div className="font-semibold flex items-center gap-2">
        {live ? "Clips from this session" : "Recent clips"}
        <span className="text-xs font-normal text-ink-3">{list.length || ""}</span>
      </div>
      <div className="text-[11px] text-ink-3 -mt-1">{live ? `Since the input went live at ${new Date(since).toLocaleTimeString()}` : "From the last 12 hours"}</div>
      {!list.length && <div className="text-xs text-ink-3 py-2">No clips yet. Mark a range and clip it, or use “Last 30 s”.</div>}
      <div className="space-y-1.5 max-h-[420px] overflow-y-auto -mx-1 px-1">
        {list.map((c) => (
          <div key={c.id} className="rounded-md border border-line p-2 text-xs">
            {editing?.id === c.id ? (
              <form className="flex gap-1.5" onSubmit={(e) => { e.preventDefault(); rename(); }}>
                <input className="input h-7 flex-1" autoFocus value={editing.title} maxLength={120} onChange={(e) => setEditing({ ...editing, title: e.target.value })} />
                <button className="btn btn-sm"><Check size={12} /></button>
              </form>
            ) : (
              <button className="text-left text-ink font-medium truncate w-full hover:text-accent" disabled={!can("recordings:write")}
                title="Rename" onClick={() => setEditing({ id: c.id, title: c.title ?? "" })}>{c.title || "Untitled clip"}</button>
            )}
            <div className="flex items-center gap-1.5 mt-1 text-ink-3">
              <Badge tone={tone(c.status)}>{c.status}</Badge>
              <span className="mono">{c.range_start_at ? new Date(c.range_start_at).toLocaleTimeString() : new Date(c.created_at).toLocaleTimeString()}</span>
              <span>· {duration(clipLen(c))}</span>
              {c.desk_id && <span title="Made from a shared clip desk"><Users size={11} /></span>}
              <div className="flex-1" />
              {c.status === "ready" && <>
                <button className="btn btn-ghost btn-sm" title="Preview" onClick={() => open(c)}><Play size={12} /></button>
                <button className="btn btn-ghost btn-sm" title="Download" onClick={() => download(`clips/${c.id}/download`).catch(toastError)}><Download size={12} /></button>
              </>}
            </div>
            {c.status === "failed" && c.error && <div className="text-bad mt-1 break-words">{c.error}</div>}
          </div>
        ))}
      </div>
      {preview && (
        <Modal title={preview.clip.title || "Clip preview"} onClose={() => setPreview(undefined)} wide>
          <video src={preview.url} controls autoPlay playsInline className="w-full rounded bg-black aspect-video" />
          <div className="text-xs text-ink-3 mt-2">{dateTime(preview.clip.range_start_at)} · {duration(clipLen(preview.clip))} · {bytes(preview.clip.bytes)}</div>
        </Modal>
      )}
    </div>
  );
}

const expiries: [number, string][] = [[86400, "1 day"], [7 * 86400, "1 week"], [30 * 86400, "30 days"], [0, "Until revoked"]];
const lengths: [number, string][] = [[60, "1 minute"], [180, "3 minutes"], [600, "10 minutes"], [1800, "30 minutes"]];

/** Shareable clip desk links for an input. */
export function DeskLinks({ inputId, inputName, hasArchive }: { inputId: string; inputName: string; hasArchive: boolean }) {
  const desks = useAsync(() => get<List<ClipDesk>>(`inputs/${inputId}/desks`).then((r) => r.data), [inputId]);
  const [form, setForm] = useState<{ name: string; expires_in_s: number; max_clip_s: number; allow_archive: boolean; allow_precise: boolean }>();
  const [copied, setCopied] = useState<string>();

  const copy = async (d: ClipDesk) => {
    try { await navigator.clipboard.writeText(d.url); setCopied(d.id); setTimeout(() => setCopied(undefined), 1500); }
    catch { window.prompt("Copy this link", d.url); }
  };
  const create = async () => {
    if (!form) return;
    try {
      const d = await post<ClipDesk>(`inputs/${inputId}/desks`, form);
      setForm(undefined); desks.reload();
      try { await navigator.clipboard.writeText(d.url); toast("Link created and copied. Anyone with it can watch this input and make clips."); }
      catch { toast("Link created."); }
    } catch (e) { toastError(e); }
  };
  const revoke = async (d: ClipDesk) => {
    if (!confirm(`Revoke “${d.name}”? The link stops working right away. Clips made with it are kept.`)) return;
    try { await del(`desks/${d.id}`); desks.reload(); } catch (e) { toastError(e); }
  };

  return (
    <div className="card p-4 space-y-2 text-xs">
      <div className="font-semibold text-sm text-ink flex items-center gap-2"><Link2 size={14} /> Share a clip desk
        <button className="btn btn-sm ml-auto" onClick={() => setForm({ name: "Social team", expires_in_s: 7 * 86400, max_clip_s: 180, allow_archive: false, allow_precise: false })}><Plus size={12} /> Link</button>
      </div>
      <div className="text-ink-3">A page where people without an account can watch {inputName} live, scrub back, and clip highlights to download.</div>
      {(desks.data ?? []).map((d) => (
        <div key={d.id} className={cx("rounded-md border border-line p-2", d.expired && "opacity-60")}>
          <div className="flex items-center gap-1.5">
            <span className="text-ink font-medium truncate flex-1">{d.name}</span>
            <button className="btn btn-sm" disabled={d.expired || !d.url} onClick={() => copy(d)}>{copied === d.id ? <Check size={12} /> : <Copy size={12} />} {copied === d.id ? "Copied" : "Copy link"}</button>
            <button className="btn btn-ghost btn-sm" title="Revoke" onClick={() => revoke(d)}><Trash2 size={12} /></button>
          </div>
          <div className="text-ink-3 mt-1">
            {d.expired ? "Expired" : d.expires_at ? `Until ${dateTime(d.expires_at)}` : "Until revoked"} · clips up to {duration(d.max_clip_s * 1000)}
            {d.allow_archive && " · archive"}{d.allow_precise && " · frame-accurate"}
            {d.last_used_at ? ` · last opened ${dateTime(d.last_used_at)}` : " · not opened yet"}
          </div>
        </div>
      ))}
      {form && (
        <Modal title="New clip desk link" onClose={() => setForm(undefined)}
          footer={<><button className="btn" onClick={() => setForm(undefined)}>Cancel</button><button className="btn btn-primary" disabled={!form.name.trim()} onClick={create}>Create and copy link</button></>}>
          <div className="space-y-3">
            <Field label="Who it's for"><input className="input" value={form.name} maxLength={80} onChange={(e) => setForm({ ...form, name: e.target.value })} /></Field>
            <div className="grid grid-cols-2 gap-2">
              <Field label="Link works for"><select className="input" value={form.expires_in_s} onChange={(e) => setForm({ ...form, expires_in_s: +e.target.value })}>
                {expiries.map(([v, l]) => <option key={v} value={v}>{l}</option>)}</select></Field>
              <Field label="Longest clip"><select className="input" value={form.max_clip_s} onChange={(e) => setForm({ ...form, max_clip_s: +e.target.value })}>
                {lengths.map(([v, l]) => <option key={v} value={v}>{l}</option>)}</select></Field>
            </div>
            <Toggle checked={form.allow_archive} disabled={!hasArchive} onChange={(v) => setForm({ ...form, allow_archive: v })} label="Allow the archive"
              hint={hasArchive ? "They can also play and clip footage older than the live window." : "This input doesn't archive its DVR footage."} />
            <Toggle checked={form.allow_precise} onChange={(v) => setForm({ ...form, allow_precise: v })} label="Allow frame-accurate clips"
              hint="Re-encodes those clips, which uses this server's CPU. Off: clips start on the nearest keyframe, no encoding." />
            <div className="text-xs text-ink-3">Anyone with the link can watch this input and make up to 60 clips an hour. Clips stay on this server. Revoke the link here at any time.</div>
          </div>
        </Modal>
      )}
    </div>
  );
}
