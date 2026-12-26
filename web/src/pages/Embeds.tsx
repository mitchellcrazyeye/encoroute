import { useEffect, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Link2, Pencil, PlaySquare, Plus, Trash2 } from "lucide-react";
import { del, get, patch, post } from "../api/client";
import type { Embed, List, Output, Route } from "../api/types";
import { useAuth } from "../lib/auth";
import { CopyField, Empty, ErrorNote, Field, Modal, PageHeader, Toggle, toastError, useAsync } from "../components/ui";

function EmbedDialog({ e, outputs, routes, preset, onClose, onSaved }: {
  e?: Embed; outputs: Output[]; routes: Route[]; preset?: string; onClose: () => void; onSaved: () => void;
}) {
  const playable = outputs.filter((o) => o.mode === "pull" && ["whep", "llhls", "hls"].includes(o.protocol));
  const b = e?.branding ?? {};
  const [f, setF] = useState({
    name: e?.name ?? "", output_id: e?.output_id ?? preset ?? playable[0]?.id ?? "", title: b.title ?? "", accent: b.accent ?? "#38bdf8",
    logo_url: b.logo_url ?? "", poster_url: b.poster_url ?? "", logo_position: b.logo_position ?? "top-right", show_live_badge: b.show_live_badge ?? true,
    origins: (e?.allowed_origins ?? []).join("\n"), require_token: e?.require_token ?? false, autoplay: e?.autoplay ?? true, muted: e?.muted ?? true,
  });
  const [err, setErr] = useState<unknown>();
  const save = async () => {
    const body: Record<string, unknown> = {
      name: f.name, require_token: f.require_token, autoplay: f.autoplay, muted: f.muted,
      allowed_origins: f.origins.split(/\s+/).filter(Boolean),
      branding: { title: f.title || undefined, accent: f.accent, logo_url: f.logo_url || undefined, poster_url: f.poster_url || undefined,
        logo_position: f.logo_position, show_live_badge: f.show_live_badge },
    };
    if (!e) body.output_id = f.output_id;
    try { if (e) await patch(`embeds/${e.id}`, body); else await post("embeds", body); onSaved(); onClose(); } catch (x) { setErr(x); }
  };
  const routeName = (o: Output) => routes.find((r) => r.id === o.route_id)?.name ?? "";
  return (
    <Modal wide title={e ? `Edit ${e.name}` : "New embeddable player"} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" onClick={save}>Save</button></>}>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Name"><input className="input" autoFocus value={f.name} onChange={(x) => setF({ ...f, name: x.target.value })} placeholder="Website player" /></Field>
        <Field label="Plays output" hint={!playable.length ? "Create a WHEP, LL-HLS or HLS pull output first." : undefined}>
          <select className="input" value={f.output_id} disabled={!!e} onChange={(x) => setF({ ...f, output_id: x.target.value })}>
            {playable.map((o) => <option key={o.id} value={o.id}>{o.name} · {o.protocol.toUpperCase()} · {routeName(o)}</option>)}
          </select></Field>
        <Field label="Title overlay"><input className="input" value={f.title} onChange={(x) => setF({ ...f, title: x.target.value })} /></Field>
        <Field label="Accent colour"><div className="flex gap-2"><input type="color" className="h-8 w-10 rounded border border-line-2 bg-transparent" value={f.accent} onChange={(x) => setF({ ...f, accent: x.target.value })} />
          <input className="input mono" value={f.accent} onChange={(x) => setF({ ...f, accent: x.target.value })} /></div></Field>
        <Field label="Logo URL (https)"><input className="input" value={f.logo_url} onChange={(x) => setF({ ...f, logo_url: x.target.value })} /></Field>
        <Field label="Logo position"><select className="input" value={f.logo_position} onChange={(x) => setF({ ...f, logo_position: x.target.value })}>
          {["top-left", "top-right", "bottom-left", "bottom-right"].map((p) => <option key={p}>{p}</option>)}</select></Field>
        <Field label="Poster URL (https)" className="col-span-2" hint="Shown while the stream is offline."><input className="input" value={f.poster_url} onChange={(x) => setF({ ...f, poster_url: x.target.value })} /></Field>
        <Field label="Allowed sites" hint="One origin per line, e.g. https://example.com. Empty: any site can embed it." className="col-span-2">
          <textarea className="input" rows={2} value={f.origins} onChange={(x) => setF({ ...f, origins: x.target.value })} /></Field>
      </div>
      <div className="grid grid-cols-2 gap-3">
        <Toggle checked={f.require_token} onChange={(v) => setF({ ...f, require_token: v })} label="Require a signed link" hint="The iframe URL must carry a token you generate here." />
        <Toggle checked={f.show_live_badge} onChange={(v) => setF({ ...f, show_live_badge: v })} label="Show LIVE badge" />
        <Toggle checked={f.autoplay} onChange={(v) => setF({ ...f, autoplay: v })} label="Autoplay" />
        <Toggle checked={f.muted} onChange={(v) => setF({ ...f, muted: v })} label="Start muted" hint="Browsers only autoplay muted video." />
      </div>
      <ErrorNote error={err} />
    </Modal>
  );
}

export default function Embeds() {
  const { can } = useAuth();
  const write = can("outputs:write");
  const [params] = useSearchParams();
  const embeds = useAsync(() => get<List<Embed>>("embeds").then((r) => r.data));
  const outputs = useAsync(() => get<List<Output>>("outputs").then((r) => r.data));
  const routes = useAsync(() => get<List<Route>>("routes").then((r) => r.data));
  const [dlg, setDlg] = useState<{ e?: Embed } | null>(null);
  const [link, setLink] = useState<{ name: string; url: string; iframe_html: string }>();
  useEffect(() => { if (params.get("output") && write) setDlg({}); }, [params, write]);
  const sign = async (e: Embed) => {
    try { const r = await post<{ url: string; iframe_html: string }>(`embeds/${e.id}/link`, { ttl_s: 30 * 86400 }); setLink({ name: e.name, ...r }); }
    catch (x) { toastError(x); }
  };
  return (
    <div>
      <PageHeader title="Embed players" sub="Branded players for your site: WebRTC or LL-HLS, as an <iframe>."
        actions={write && <button className="btn btn-primary" onClick={() => setDlg({})}><Plus size={14} /> Player</button>} />
      <ErrorNote error={embeds.error} />
      {embeds.data?.length ? (
        <div className="p-4 md:p-6 grid grid-cols-[repeat(auto-fill,minmax(min(100%,420px),1fr))] gap-4">
          {embeds.data.map((e) => (
            <div key={e.id} className="card overflow-hidden">
              {!e.require_token ? <iframe src={e.url} className="w-full aspect-video bg-black" allow="autoplay; fullscreen" title={e.name} /> :
                <div className="w-full aspect-video bg-black grid place-items-center text-xs text-ink-3">Needs a signed link to preview</div>}
              <div className="p-3 space-y-2">
                <div className="flex items-center gap-2">
                  <span className="font-medium flex-1 truncate">{e.name}</span>
                  <span className="chip bg-line text-ink-2">{e.tech}</span>
                  {write && <>
                    {e.require_token && <button className="btn btn-sm" onClick={() => sign(e)}><Link2 size={12} /> Signed link</button>}
                    <button className="btn btn-ghost btn-sm" onClick={() => setDlg({ e })}><Pencil size={13} /></button>
                    <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm(`Delete player "${e.name}"?`)) { await del(`embeds/${e.id}`).catch(toastError); embeds.reload(); } }}><Trash2 size={13} /></button>
                  </>}
                </div>
                {!e.require_token && <CopyField label="Embed code" value={e.iframe_html} />}
                {!e.require_token && <CopyField label="Link" value={e.url} />}
              </div>
            </div>
          ))}
        </div>
      ) : <Empty icon={<PlaySquare size={28} />} title="No players yet" action={write && <button className="btn btn-primary" onClick={() => setDlg({})}><Plus size={14} /> New player</button>}>
        A player plays one WHEP, LL-HLS or HLS output, with your logo, colours and allowed sites.</Empty>}
      {dlg && <EmbedDialog e={dlg.e} outputs={outputs.data ?? []} routes={routes.data ?? []} preset={params.get("output") ?? undefined}
        onClose={() => setDlg(null)} onSaved={embeds.reload} />}
      {link && (
        <Modal title={`Signed link: ${link.name}`} onClose={() => setLink(undefined)} footer={<button className="btn btn-primary" onClick={() => setLink(undefined)}>Done</button>}>
          <p className="text-xs text-ink-2">Valid for 30 days. Anyone with this link can watch.</p>
          <CopyField label="Embed code" value={link.iframe_html} />
          <CopyField label="Link" value={link.url} />
        </Modal>
      )}
    </div>
  );
}
