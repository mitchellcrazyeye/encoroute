import { useState } from "react";
import { Database, Pencil, Plus, Trash2, Zap } from "lucide-react";
import { del, get, patch, post } from "../api/client";
import type { List, StorageTarget } from "../api/types";
import { useAuth } from "../lib/auth";
import { Badge, Empty, ErrorNote, Field, Modal, PageHeader, Toggle, toast, toastError, useAsync } from "../components/ui";
import { StorageUsagePanel } from "../components/StorageUsage";

function StorageDialog({ t, onClose, onSaved }: { t?: StorageTarget; onClose: () => void; onSaved: () => void }) {
  const [f, setF] = useState({
    name: t?.name ?? "", kind: t?.kind ?? "s3", endpoint: t?.endpoint ?? "", region: t?.region ?? "auto", bucket: t?.bucket ?? "",
    path_prefix: t?.path_prefix ?? "", force_path_style: t?.force_path_style ?? false, access_key: "", secret_key: "",
    public_base_url: t?.public_base_url ?? "", is_default: t?.is_default ?? false,
  });
  const [err, setErr] = useState<unknown>();
  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setF({ ...f, [k]: e.target.value });
  const save = async () => {
    const body: Record<string, unknown> = { ...f };
    if (!f.access_key) delete body.access_key;
    if (!f.secret_key) delete body.secret_key;
    if (t) delete body.kind;
    try { if (t) await patch(`storage-targets/${t.id}`, body); else await post("storage-targets", body); onSaved(); onClose(); } catch (e) { setErr(e); }
  };
  return (
    <Modal title={t ? `Edit ${t.name}` : "New storage target"} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" onClick={save}>Save</button></>}>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Name"><input className="input" autoFocus value={f.name} onChange={set("name")} placeholder="Cloudflare R2" /></Field>
        <Field label="Type"><select className="input" value={f.kind} disabled={!!t} onChange={set("kind")}><option value="s3">S3-compatible</option><option value="local">Local disk</option></select></Field>
      </div>
      {f.kind === "s3" && <>
        <Field label="Endpoint" hint="AWS: leave empty. R2: https://<account>.r2.cloudflarestorage.com. MinIO: its URL."><input className="input mono" value={f.endpoint} onChange={set("endpoint")} /></Field>
        <div className="grid grid-cols-2 gap-3">
          <Field label="Bucket"><input className="input mono" value={f.bucket} onChange={set("bucket")} /></Field>
          <Field label="Region"><input className="input mono" value={f.region} onChange={set("region")} /></Field>
          <Field label="Access key ID" hint={t?.access_key_hint ? `Stored: ${t.access_key_hint}` : undefined}><input className="input mono" name="s3-access-key-id" autoComplete="off" data-1p-ignore data-lpignore="true" data-bwignore="true" value={f.access_key} onChange={set("access_key")} /></Field>
          <Field label="Secret access key" hint={t?.has_secret_key ? "Stored. Leave blank to keep." : undefined}><input className="input mono" type="password" autoComplete="new-password" data-1p-ignore data-lpignore="true" data-bwignore="true" value={f.secret_key} onChange={set("secret_key")} /></Field>
        </div>
        <Field label="Public base URL (optional)" hint="If the bucket is public or behind a CDN, links use this instead of presigned URLs."><input className="input mono" value={f.public_base_url} onChange={set("public_base_url")} /></Field>
        <Toggle checked={f.force_path_style} onChange={(v) => setF({ ...f, force_path_style: v })} label="Path-style URLs" hint="Needed for MinIO and some S3-compatible services." />
      </>}
      <Field label="Path prefix"><input className="input mono" value={f.path_prefix} onChange={set("path_prefix")} placeholder="encoroute/" /></Field>
      <Toggle checked={f.is_default} onChange={(v) => setF({ ...f, is_default: v })} label="Default target for clips and uploads" />
      <ErrorNote error={err} />
    </Modal>
  );
}

export default function Storage() {
  const { can } = useAuth();
  const write = can("storage:write");
  const list = useAsync(() => get<List<StorageTarget>>("storage-targets").then((r) => r.data));
  const [dlg, setDlg] = useState<{ t?: StorageTarget } | null>(null);
  const test = async (t: StorageTarget) => {
    try {
      const r = await post<{ ok: boolean; error?: string; latency_ms?: number }>(`storage-targets/${t.id}/test`);
      toast(r.ok ? `${t.name}: write, read and delete OK${r.latency_ms ? ` (${r.latency_ms} ms)` : ""}` : `${t.name}: ${r.error}`, r.ok ? "ok" : "bad");
    } catch (e) { toastError(e); }
  };
  return (
    <div>
      <PageHeader title="Storage" sub="How much is stored on this server and in each bucket, and where clips and recordings are uploaded." />
      <StorageUsagePanel />
      <div className="px-4 md:px-6 pt-2 pb-3 flex items-center justify-between">
        <h2 className="text-sm font-semibold uppercase tracking-wide text-ink-3">Upload targets</h2>
        {write && <button className="btn btn-primary btn-sm" onClick={() => setDlg({})}><Plus size={14} /> Target</button>}
      </div>
      <ErrorNote error={list.error} />
      {list.data?.length ? (
        <table className="table">
          <thead><tr><th>Name</th><th>Type</th><th>Location</th><th>Credentials</th><th /></tr></thead>
          <tbody>
            {list.data.map((t) => (
              <tr key={t.id}>
                <td><div className="flex items-center gap-2 font-medium">{t.name}{t.is_default && <Badge tone="accent">default</Badge>}</div></td>
                <td className="text-ink-2">{t.kind === "s3" ? "S3" : "Local"}</td>
                <td className="mono text-xs text-ink-2">{t.kind === "s3" ? `${t.endpoint || "aws"} / ${t.bucket}/${t.path_prefix}` : `data/storage/${t.path_prefix}`}</td>
                <td className="text-xs text-ink-3">{t.kind === "s3" ? `${t.access_key_hint ?? "none"} · ${t.has_secret_key ? "secret stored" : "no secret"}` : "—"}</td>
                <td className="text-right whitespace-nowrap">
                  <button className="btn btn-sm" onClick={() => test(t)}><Zap size={12} /> Test</button>
                  {write && <>
                    <button className="btn btn-ghost btn-sm" onClick={() => setDlg({ t })}><Pencil size={13} /></button>
                    <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm(`Delete "${t.name}"?`)) { await del(`storage-targets/${t.id}`).catch(toastError); list.reload(); } }}><Trash2 size={13} /></button>
                  </>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty icon={<Database size={28} />} title="No storage targets" />}
      {dlg && <StorageDialog t={dlg.t} onClose={() => setDlg(null)} onSaved={list.reload} />}
    </div>
  );
}
