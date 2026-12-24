import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { Trash2 } from "lucide-react";
import { del, patch, post } from "../../api/client";
import type { Output, PlaybackURL } from "../../api/types";
import { useAuth } from "../../lib/auth";
import { duration } from "../../lib/format";
import { LivePlayer } from "../LivePlayer";
import { Badge, CopyField, Drawer, Field, ModeBadge, Section, Toggle, toast, toastError } from "../ui";
import { useGraphCtx } from "./data";

export function OutputPanel({ output, onClose }: { output: Output; onClose: () => void }) {
  const { graph, reload } = useGraphCtx();
  const { can } = useAuth();
  const write = can("outputs:write");
  const route = graph.routes.find((r) => r.id === output.route_id);
  const profile = graph.profiles.find((p) => p.id === route?.profile_id);
  const s = output.status;
  const [f, setF] = useState({ name: output.name, enabled: output.enabled, url: output.url ?? "", stream_key: "", access: output.access, rendition: output.rendition ?? "" });
  const [signed, setSigned] = useState<PlaybackURL[]>();
  useEffect(() => {
    setF({ name: output.name, enabled: output.enabled, url: output.url ?? "", stream_key: "", access: output.access, rendition: output.rendition ?? "" });
    setSigned(undefined);
  }, [output.id, output.updated_at]); // eslint-disable-line react-hooks/exhaustive-deps
  const dirty = f.name !== output.name || f.enabled !== output.enabled || f.url !== (output.url ?? "") || !!f.stream_key ||
    f.access !== output.access || f.rendition !== (output.rendition ?? "");

  const save = async () => {
    try {
      const body: Record<string, unknown> = { name: f.name, enabled: f.enabled, rendition: f.rendition };
      if (output.mode === "push") { body.url = f.url; if (f.stream_key) body.stream_key = f.stream_key; }
      else body.access = f.access;
      await patch(`outputs/${output.id}`, body);
      toast("Output saved");
      reload();
    } catch (e) { toastError(e); }
  };
  const sign = async () => {
    try { setSigned((await post<{ playback: PlaybackURL[] }>(`outputs/${output.id}/token`, { ttl_s: 86400 })).playback); }
    catch (e) { toastError(e); }
  };
  const remove = async () => {
    if (!confirm(`Delete output "${output.name}"?`)) return;
    try { await del(`outputs/${output.id}`); onClose(); reload(); } catch (e) { toastError(e); }
  };
  const urls = signed ?? output.playback ?? [];
  const playable = output.mode === "pull" && ["whep", "llhls", "hls"].includes(output.protocol) && (output.access === "public" || signed);
  const purl = urls[0]?.url;

  return (
    <Drawer title={output.name} sub={`Output · ${output.mode} · ${output.protocol.toUpperCase()} · route ${route?.name ?? "?"}`} onClose={onClose}
      actions={write && <button className="btn btn-ghost btn-sm text-bad" onClick={remove} title="Delete output"><Trash2 size={14} /></button>}>
      <Section title="Status" right={<Badge tone={s?.state === "live" ? "live" : s?.state === "retrying" || s?.state === "error" || s?.state === "incompatible" ? "bad" : "neutral"}>{s?.state ?? "idle"}</Badge>}>
        <div className="text-xs text-ink-2 space-y-1">
          {s?.since && <div>For {duration(Date.now() - s.since)}{s.attempts ? ` · attempt ${s.attempts}` : ""}{s.viewers ? ` · ${s.viewers} viewer(s)` : ""}</div>}
          {s?.error && <div className="text-bad break-words">{s.error}</div>}
          {s?.plan && (
            <div className="rounded-md bg-panel-2/60 p-2.5 space-y-1">
              <div className="flex items-center gap-2"><ModeBadge mode={s.plan.mode} />{s.plan.audio_convert && <span className="text-audio">Audio → {s.plan.audio_convert.toUpperCase()}</span>}</div>
              {s.plan.notes?.map((n, i) => <div key={i} className="text-ink-3">{n}</div>)}
              {s.plan.incompatible && <div className="text-bad">{s.plan.incompatible}</div>}
              {s.plan.suggest && <div className="text-warn">{s.plan.suggest}</div>}
            </div>
          )}
        </div>
      </Section>

      {output.mode === "pull" && (
        <Section title="Playback">
          {playable && purl && (
            <LivePlayer whep={output.protocol === "whep" ? purl : undefined} hls={output.protocol !== "whep" ? purl : undefined} />
          )}
          {urls.map((u) => <div key={u.url}><CopyField label={u.protocol} value={u.url} />{u.note && <div className="text-[11px] text-ink-3 mt-0.5">{u.note}</div>}</div>)}
          {output.access === "token" && (
            <button className="btn btn-sm" onClick={sign}>{signed ? "New 24 h token" : "Get a signed URL (24 h)"}</button>
          )}
          {["whep", "llhls", "hls"].includes(output.protocol) && (
            <Link to={`/players?output=${output.id}`} className="block text-xs text-accent hover:underline">Make an embeddable player →</Link>
          )}
        </Section>
      )}

      <Section title="Settings" collapsible defaultOpen={false}>
        <fieldset disabled={!write} className="space-y-3">
          <Field label="Name"><input className="input" value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
          <Toggle checked={f.enabled} onChange={(v) => setF({ ...f, enabled: v })} label="Enabled" />
          {output.mode === "push" ? (
            <>
              <Field label="URL"><input className="input mono" value={f.url} onChange={(e) => setF({ ...f, url: e.target.value })} /></Field>
              {output.protocol.startsWith("rtmp") && (
                <Field label="Stream key" hint={output.has_stream_key ? `Stored key ends in ${output.stream_key_hint ?? "…"}. Type a new one to replace it.` : "No key stored."}>
                  <input className="input mono" type="password" autoComplete="new-password" data-1p-ignore data-lpignore="true" data-bwignore="true" value={f.stream_key} onChange={(e) => setF({ ...f, stream_key: e.target.value })} placeholder="••••••••" />
                </Field>
              )}
            </>
          ) : (
            <Field label="Access"><select className="input" value={f.access} onChange={(e) => setF({ ...f, access: e.target.value as Output["access"] })}><option value="public">Public</option><option value="token">Signed token</option></select></Field>
          )}
          {profile && profile.renditions.length > 1 && (
            <Field label="Rendition"><select className="input" value={f.rendition} onChange={(e) => setF({ ...f, rendition: e.target.value })}>
              <option value="">First ({profile.renditions[0].name})</option>
              {profile.renditions.map((r) => <option key={r.name} value={r.name}>{r.name}</option>)}
            </select></Field>
          )}
          {write && <div className="flex justify-end"><button className="btn btn-primary" disabled={!dirty} onClick={save}>Save</button></div>}
        </fieldset>
      </Section>
    </Drawer>
  );
}
