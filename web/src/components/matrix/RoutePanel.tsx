import { useEffect, useState } from "react";
import { Plus, Trash2 } from "lucide-react";
import { del, patch } from "../../api/client";
import type { AudioMap, Route } from "../../api/types";
import { useAuth } from "../../lib/auth";
import { useStats } from "../../lib/live";
import { Drawer, Field, ModeBadge, Section, Toggle, toast, toastError } from "../ui";
import { AudioRouting } from "./AudioRouting";
import { useGraphCtx } from "./data";

export function RoutePanel({ route, onClose, onAddOutput, onSelectOutput }: {
  route: Route; onClose: () => void; onAddOutput: () => void; onSelectOutput: (id: string) => void;
}) {
  const { graph, reload } = useGraphCtx();
  const { can } = useAuth();
  const write = can("routes:write");
  const input = graph.inputs.find((i) => i.id === route.input_id);
  const st = useStats(route.input_id, input?.status);
  const [name, setName] = useState(route.name);
  const [enabled, setEnabled] = useState(route.enabled);
  const [profile, setProfile] = useState(route.profile_id ?? "");
  const [amap, setAmap] = useState<AudioMap | null>(route.audio_map ?? null);
  const [audioIn, setAudioIn] = useState(route.audio_input_id ?? "");
  const [audioMode, setAudioMode] = useState(route.audio_mode ?? "replace");
  const resetForm = () => {
    setName(route.name); setEnabled(route.enabled); setProfile(route.profile_id ?? ""); setAmap(route.audio_map ?? null);
    setAudioIn(route.audio_input_id ?? ""); setAudioMode(route.audio_mode ?? "replace");
  };
  useEffect(resetForm, [route.id, route.updated_at]); // eslint-disable-line react-hooks/exhaustive-deps
  const dirty = name !== route.name || enabled !== route.enabled || profile !== (route.profile_id ?? "") ||
    JSON.stringify(amap) !== JSON.stringify(route.audio_map ?? null) ||
    audioIn !== (route.audio_input_id ?? "") || audioMode !== (route.audio_mode ?? "replace");
  const audioChoices = graph.inputs.filter((i) => i.id !== route.input_id)
    .sort((a, b) => Number(b.mode === "file") - Number(a.mode === "file") || a.name.localeCompare(b.name));
  const outs = graph.outputs.filter((o) => o.route_id === route.id);
  const prof = graph.profiles.find((p) => p.id === profile);

  const save = async () => {
    if (profile && !route.profile_id && !confirm(`Attach "${prof?.name}"? Video will be encoded for this route's outputs whenever they are in use.`)) return;
    try {
      // Send only what changed, so a stale form can never overwrite a field (e.g. clear the profile).
      const body: Record<string, unknown> = {};
      if (name !== route.name) body.name = name;
      if (enabled !== route.enabled) body.enabled = enabled;
      if (profile !== (route.profile_id ?? "")) body.profile_id = profile;
      if (JSON.stringify(amap) !== JSON.stringify(route.audio_map ?? null)) body.audio_map = amap ?? null;
      if (audioIn !== (route.audio_input_id ?? "")) body.audio_input_id = audioIn;
      if (audioMode !== (route.audio_mode ?? "replace")) body.audio_mode = audioMode;
      await patch(`routes/${route.id}`, body);
      toast("Route saved");
      reload();
    } catch (e) { toastError(e); }
  };
  const remove = async () => {
    if (!confirm(`Delete route "${route.name}" and its ${outs.length} output(s)?`)) return;
    try { await del(`routes/${route.id}`); onClose(); reload(); } catch (e) { toastError(e); }
  };

  return (
    <Drawer title={route.name} sub={`Route from ${input?.name ?? "?"}`} onClose={onClose}
      actions={write && <button className="btn btn-ghost btn-sm text-bad" onClick={remove} title="Delete route"><Trash2 size={14} /></button>}>
      <Section title="Processing" right={<ModeBadge mode={route.mode} />}>
        <fieldset disabled={!write} className="space-y-3">
          <Field label="Name"><input className="input" value={name} onChange={(e) => setName(e.target.value)} /></Field>
          <Toggle checked={enabled} onChange={setEnabled} label="Enabled" />
          <Field label="Transcode profile"
            hint={profile ? <span className="text-encode">Video is encoded for this route ({prof?.renditions.map((r) => r.name).join(", ")}). One shared ffmpeg runs only while an output uses it.</span>
              : "Passthrough. Packets are repackaged for each protocol; nothing is encoded."}>
            <select className="input" value={profile} onChange={(e) => setProfile(e.target.value)}>
              <option value="">Passthrough (no encoding)</option>
              {graph.profiles.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
            </select>
          </Field>
        </fieldset>
      </Section>

      <Section title="Audio source">
        <fieldset disabled={!write} className="space-y-3">
          <Field label="Sound comes from"
            hint={audioIn ? "Copied, not encoded. Gaps between files, or while that input is down, are filled with silence so the sound never drops out."
              : "This input's own audio. Pick a media-files input to put music under a silent camera."}>
            <select className="input" value={audioIn} onChange={(e) => setAudioIn(e.target.value)}>
              <option value="">{input?.name ?? "This input"} (its own audio)</option>
              {audioChoices.map((i) => <option key={i.id} value={i.id}>{i.mode === "file" ? "♪ " : ""}{i.name}</option>)}
            </select>
          </Field>
          {audioIn && (
            <Field label="How" hint={audioMode === "add"
              ? "Keeps this input's audio as the first track and adds the other as a second. RTMP and HLS carry one track, so they keep this input's own audio: use Replace for them."
              : "The other input's audio is used instead of this one's."}>
              <select className="input" value={audioMode} onChange={(e) => setAudioMode(e.target.value as Route["audio_mode"])}>
                <option value="replace">Replace the audio</option>
                <option value="add">Add as an extra track (SRT, RTSP)</option>
              </select>
            </Field>
          )}

        </fieldset>
      </Section>

      <Section title={<span className="flex items-center gap-2">Audio routing <span className="chip bg-line text-ink-3 normal-case tracking-normal">Advanced</span></span>}
        collapsible defaultOpen={!!route.audio_map}>
        <AudioRouting value={amap} onChange={setAmap} sources={st?.tracks ?? []} disabled={!write} />
      </Section>

      {write && dirty && (
        <div className="sticky top-0 flex justify-end gap-2 px-5 py-2.5 border-b border-line bg-panel-2/80 backdrop-blur">
          <span className="text-xs text-ink-3 mr-auto self-center">Unsaved changes</span>
          <button className="btn btn-sm" onClick={resetForm}>Reset</button>
          <button className="btn btn-sm btn-primary" onClick={save}>Save</button>
        </div>
      )}

      <Section title={`Outputs (${outs.length})`} right={can("outputs:write") && <button className="btn btn-sm" onClick={onAddOutput}><Plus size={12} /> Output</button>}>
        {outs.map((o) => (
          <button key={o.id} onClick={() => onSelectOutput(o.id)} className="w-full flex items-center gap-2 rounded-md px-2.5 h-9 bg-panel-2/50 hover:bg-panel-2 text-left">
            <span className="flex-1 truncate">{o.name}</span>
            <span className="chip bg-line text-ink-2">{o.protocol}</span>
            <span className="text-[11px] text-ink-3 capitalize w-16 text-right">{o.status?.state}</span>
          </button>
        ))}
        {!outs.length && <div className="text-xs text-ink-3">No outputs yet.</div>}
      </Section>
    </Drawer>
  );
}
