import { useState } from "react";
import { KeyRound, Plus } from "lucide-react";
import { del, get, post } from "../api/client";
import type { APIKey, List, Scope } from "../api/types";
import { ago, dateTime } from "../lib/format";
import { Badge, CopyField, Empty, ErrorNote, Field, Modal, PageHeader, cx, toastError, useAsync } from "../components/ui";

const presets: Record<string, string[]> = {
  "Read only": ["inputs:read", "routes:read", "outputs:read", "stats:read", "events:read", "recordings:read", "dvr:read"],
  "Clipping bot": ["inputs:read", "dvr:read", "clips:write", "recordings:read"],
  "Automation": ["inputs:read", "inputs:write", "routes:read", "routes:write", "outputs:read", "outputs:write", "stats:read", "events:read"],
};

function CreateKey({ scopes, onClose, onCreated }: { scopes: Scope[]; onClose: () => void; onCreated: () => void }) {
  const [f, setF] = useState({ name: "", environment: "live", expires_in_days: 0, scopes: presets["Read only"], cidrs: "" });
  const [key, setKey] = useState<string>();
  const [err, setErr] = useState<unknown>();
  const toggle = (s: string) => setF({ ...f, scopes: f.scopes.includes(s) ? f.scopes.filter((x) => x !== s) : [...f.scopes, s] });
  const create = async () => {
    try {
      const r = await post<{ key: string }>("api-keys", { name: f.name, environment: f.environment, scopes: f.scopes,
        expires_in_days: f.expires_in_days || undefined, allowed_cidrs: f.cidrs.split(/[\s,]+/).filter(Boolean) });
      setKey(r.key);
      onCreated();
    } catch (e) { setErr(e); }
  };
  if (key)
    return (
      <Modal title="API key created" onClose={onClose} footer={<button className="btn btn-primary" onClick={onClose}>I've stored it</button>}>
        <div className="rounded-md border border-warn/30 bg-warn/10 text-warn text-xs px-3 py-2">Copy it now. It is shown only once and cannot be recovered.</div>
        <CopyField value={key} />
        <div className="text-xs text-ink-3">Send it as <span className="mono">Authorization: Bearer {key.slice(0, 12)}…</span></div>
      </Modal>
    );
  const groups = scopes.reduce<Record<string, Scope[]>>((a, s) => ((a[s.name.split(":")[0]] ??= []).push(s), a), {});
  return (
    <Modal wide title="New API key" onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" disabled={!f.name || !f.scopes.length} onClick={create}>Create key</button></>}>
      <div className="grid grid-cols-3 gap-3">
        <Field label="Name"><input className="input" autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder="CI clipping bot" /></Field>
        <Field label="Environment" hint="Prefix enc_live_ or enc_test_."><select className="input" value={f.environment} onChange={(e) => setF({ ...f, environment: e.target.value })}><option value="live">Live</option><option value="test">Test</option></select></Field>
        <Field label="Expires"><select className="input" value={f.expires_in_days} onChange={(e) => setF({ ...f, expires_in_days: +e.target.value })}>
          {[[0, "Never"], [7, "7 days"], [30, "30 days"], [90, "90 days"], [365, "1 year"]].map(([v, l]) => <option key={v} value={v}>{l}</option>)}</select></Field>
      </div>
      <div>
        <div className="flex items-center gap-2 mb-1"><span className="label mb-0">Scopes</span>
          {Object.entries(presets).map(([n, s]) => <button key={n} className="btn btn-sm" onClick={() => setF({ ...f, scopes: s })}>{n}</button>)}</div>
        <div className="grid grid-cols-3 gap-x-4 gap-y-2 rounded-md border border-line-2 p-3">
          {Object.entries(groups).map(([g, ss]) => (
            <div key={g}>{ss.map((s) => (
              <label key={s.name} className="flex items-start gap-2 text-xs py-0.5" title={s.description}>
                <input type="checkbox" className="mt-0.5" checked={f.scopes.includes(s.name)} onChange={() => toggle(s.name)} />
                <span><span className="mono">{s.name}</span><span className="block text-[10.5px] text-ink-3 leading-tight">{s.description}</span></span>
              </label>))}</div>
          ))}
        </div>
      </div>
      <Field label="Allowed IPs (optional)" hint="CIDRs, e.g. 203.0.113.0/24. Empty: any address."><input className="input mono" value={f.cidrs} onChange={(e) => setF({ ...f, cidrs: e.target.value })} /></Field>
      <ErrorNote error={err} />
    </Modal>
  );
}

export default function Keys() {
  const keys = useAsync(() => get<List<APIKey>>("api-keys?limit=200").then((r) => r.data));
  const scopes = useAsync(() => get<{ scopes: Scope[] }>("scopes").then((r) => r.scopes));
  const [open, setOpen] = useState(false);
  const [showRevoked, setShowRevoked] = useState(false);
  const list = (keys.data ?? []).filter((k) => showRevoked || !k.revoked_at);
  return (
    <div>
      <PageHeader title="API keys" sub={<>Scoped, revocable keys for the REST API. <a href="/api/docs" target="_blank" className="text-accent hover:underline">API reference →</a></>}
        actions={<button className="btn btn-primary" onClick={() => setOpen(true)}><Plus size={14} /> API key</button>} />
      <ErrorNote error={keys.error} />
      {list.length ? (
        <table className="table">
          <thead><tr><th>Name</th><th>Key</th><th>Scopes</th><th>Last used</th><th>Expires</th><th /></tr></thead>
          <tbody>
            {list.map((k) => (
              <tr key={k.id} className={cx(!!k.revoked_at && "opacity-50")}>
                <td className="font-medium">{k.name}</td>
                <td className="mono text-xs">{k.prefix}…</td>
                <td className="max-w-md"><div className="flex flex-wrap gap-1">{k.scopes.slice(0, 6).map((s) => <span key={s} className="chip bg-line text-ink-2 normal-case">{s}</span>)}{k.scopes.length > 6 && <span className="text-xs text-ink-3">+{k.scopes.length - 6}</span>}</div></td>
                <td className="text-ink-2">{ago(k.last_used_at)}{k.last_used_ip && <div className="text-[10.5px] text-ink-3 mono">{k.last_used_ip}</div>}</td>
                <td className="text-ink-2">{k.revoked_at ? <Badge tone="bad">revoked</Badge> : k.expires_at ? dateTime(k.expires_at) : "never"}</td>
                <td className="text-right">{!k.revoked_at && <button className="btn btn-sm btn-danger" onClick={async () => {
                  if (confirm(`Revoke "${k.name}"? Anything using it stops working immediately.`)) { await del(`api-keys/${k.id}`).catch(toastError); keys.reload(); }
                }}>Revoke</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty icon={<KeyRound size={28} />} title="No API keys" />}
      <label className="flex items-center gap-2 px-4 md:px-6 py-3 text-xs text-ink-3"><input type="checkbox" checked={showRevoked} onChange={(e) => setShowRevoked(e.target.checked)} /> Show revoked keys</label>
      {open && <CreateKey scopes={scopes.data ?? []} onClose={() => setOpen(false)} onCreated={keys.reload} />}
    </div>
  );
}
