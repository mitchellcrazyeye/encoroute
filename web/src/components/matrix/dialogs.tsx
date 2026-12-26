import { useState } from "react";
import { post } from "../../api/client";
import type { Input, MediaOptions, Output, Route, Timelapse } from "../../api/types";
import { intervalPresets } from "./TimelapsePanel";
import { PlaybackOptions, PlaylistEditor, defaultMediaOptions } from "./Playlist";
import { CopyField, ErrorNote, Field, Modal, Toggle } from "../ui";
import { useGraphCtx } from "./data";

const testPresets = ["2160p30", "1080p60", "1080p30", "720p60", "720p30", "480p30"];

export function AddInputDialog({ onClose, onCreated }: { onClose: () => void; onCreated: (i: Input) => void }) {
  const [f, setF] = useState({ name: "", mode: "push" as Input["mode"], source_url: "", preset: "1080p30", label: "", on_demand: false });
  const [media, setMedia] = useState<MediaOptions>(defaultMediaOptions);
  const [err, setErr] = useState<unknown>();
  const [created, setCreated] = useState<Input>();
  const [busy, setBusy] = useState(false);
  const submit = async () => {
    setBusy(true);
    setErr(undefined);
    try {
      const body: Record<string, unknown> = { name: f.name, mode: f.mode };
      if (f.mode === "pull") {
        const scheme = f.source_url.trim().split(":")[0].toLowerCase();
        Object.assign(body, { source_url: f.source_url.trim(), on_demand: f.on_demand, protocol: scheme === "https" || scheme === "http" ? "hls" : scheme });
      }
      if (f.mode === "test") Object.assign(body, { source_url: `test://${f.preset}`, ...(f.label ? { test_options: { label: f.label } } : {}) });
      if (f.mode === "file") Object.assign(body, { media_options: media });
      const i = await post<Input>("inputs", body);
      onCreated(i);
      if (i.mode === "push") setCreated(i);
      else onClose();
    } catch (e) {
      setErr(e);
    } finally {
      setBusy(false);
    }
  };
  if (created)
    return (
      <Modal title={`${created.name} created`} onClose={onClose} footer={<button className="btn btn-primary" onClick={onClose}>Done</button>}>
        <p className="text-ink-2">Point your encoder at one of these. The stream key is shown only now; you can rotate it later.</p>
        {created.ingest?.map((u) => (
          <div key={u.protocol + u.url} className="space-y-1.5">
            <div className="text-[11px] font-semibold uppercase tracking-wider text-ink-2">{u.protocol}</div>
            {u.server ? (
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-2"><CopyField label="Server" value={u.server} /><CopyField label="Stream key" value={u.stream_key ?? ""} secret /></div>
            ) : <CopyField value={u.url} secret={u.url.includes(created.stream_key ?? "\u0000")} />}
            {u.note && <div className="text-[11px] text-ink-3">{u.note}</div>}
          </div>
        ))}
      </Modal>
    );
  return (
    <Modal title="Add input" onClose={onClose} wide={f.mode === "file"}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" disabled={busy || !f.name || (f.mode === "file" && !media.items.length)} onClick={submit}>Create</button></>}>
      <Field label="Name"><input className="input" autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder={f.mode === "file" ? "Music" : "Studio A"} /></Field>
      <div className="grid grid-cols-2 md:grid-cols-4 gap-2">
        {([["push", "Push", "Encoder sends to Encoroute: RTMP, SRT, RTSP, WHIP"], ["pull", "Pull", "Encoroute fetches a URL: RTMP, SRT, RTSP, HLS"], ["file", "Media files", "Plays uploaded video or audio: music, loops, playlists"], ["test", "Test pattern", "Bars, timecode and 1 kHz tone"]] as const).map(([m, l, h]) => (
          <button key={m} type="button" onClick={() => setF({ ...f, mode: m })}
            className={`text-left rounded-md border p-2.5 ${f.mode === m ? "border-accent bg-accent/8" : "border-line-2 hover:border-[#3a4457]"}`}>
            <div className="font-medium">{l}</div><div className="text-[11px] text-ink-3 mt-0.5 leading-snug">{h}</div>
          </button>
        ))}
      </div>
      {f.mode === "pull" && (
        <>
          <Field label="Source URL" hint="rtmp://, rtmps://, srt://, rtsp://, rtsps:// or an https:// HLS playlist. Credentials in the URL are stored encrypted.">
            <input className="input mono" value={f.source_url} onChange={(e) => setF({ ...f, source_url: e.target.value })} placeholder="srt://encoder.example.com:9000?streamid=…" />
          </Field>
          <Toggle checked={f.on_demand} onChange={(v) => setF({ ...f, on_demand: v })} label="Pull on demand"
            hint="Only connect while a viewer or destination needs the stream. Off: always connected." />
        </>
      )}
      {f.mode === "test" && (
        <div className="grid grid-cols-2 gap-3">
          <Field label="Preset"><select className="input" value={f.preset} onChange={(e) => setF({ ...f, preset: e.target.value })}>{testPresets.map((p) => <option key={p}>{p}</option>)}</select></Field>
          <Field label="Label (optional)"><input className="input" value={f.label} onChange={(e) => setF({ ...f, label: e.target.value })} placeholder="STUDIO A" /></Field>
        </div>
      )}
      {f.mode === "file" && (
        <>
          <Field label="Playlist" hint="Files play in this order, copied as they are: no encoding while they play.">
            <PlaylistEditor items={media.items} onChange={(items) => setMedia({ ...media, items })} />
          </Field>
          <PlaybackOptions value={media} onChange={setMedia} />
          <div className="text-[11px] text-ink-3 leading-snug">
            To put music under another stream, create this input, then open that stream's route and choose this input as its audio.
          </div>
        </>
      )}
      <ErrorNote error={err} />
    </Modal>
  );
}

export function AddRouteDialog({ input, onClose, onCreated }: { input: Input; onClose: () => void; onCreated: (r: Route) => void }) {
  const { graph } = useGraphCtx();
  const [name, setName] = useState("");
  const [profile, setProfile] = useState("");
  const [err, setErr] = useState<unknown>();
  const submit = async () => {
    try {
      const r = await post<Route>("routes", { input_id: input.id, name: name || undefined, profile_id: profile || undefined });
      onCreated(r);
      onClose();
    } catch (e) { setErr(e); }
  };
  return (
    <Modal title={`New route from ${input.name}`} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" onClick={submit}>Create</button></>}>
      <Field label="Name"><input className="input" autoFocus value={name} onChange={(e) => setName(e.target.value)} placeholder={`${input.name} → destinations`} /></Field>
      <Field label="Processing" hint={profile ? "Video will be encoded for outputs on this route while they are in use." : "Passthrough: packets are repackaged, nothing is encoded."}>
        <select className="input" value={profile} onChange={(e) => setProfile(e.target.value)}>
          <option value="">Passthrough (no encoding)</option>
          {graph.profiles.map((p) => <option key={p.id} value={p.id}>Transcode: {p.name}</option>)}
        </select>
      </Field>
      <ErrorNote error={err} />
    </Modal>
  );
}

const pushProtocols = ["rtmp", "rtmps", "srt", "rtsp", "rtsps"];
const pullProtocols = [["whep", "WebRTC (WHEP)"], ["llhls", "LL-HLS"], ["hls", "HLS"], ["rtmp", "RTMP"], ["srt", "SRT"], ["rtsp", "RTSP"]];
const presets: Record<string, string> = {
  "YouTube": "rtmp://a.rtmp.youtube.com/live2", "Twitch": "rtmp://live.twitch.tv/app", "Facebook": "rtmps://live-api-s.facebook.com:443/rtmp/"
};

export function AddOutputDialog({ route, onClose, onCreated, onCreatedTimelapse }: {
  route: Route; onClose: () => void; onCreated: (o: Output) => void; onCreatedTimelapse?: (t: Timelapse) => void;
}) {
  const { graph } = useGraphCtx();
  const profile = graph.profiles.find((p) => p.id === route.profile_id);
  const [f, setF] = useState({ name: "", mode: "push" as "push" | "pull" | "timelapse", protocol: "rtmp", url: "", stream_key: "", access: "public", rendition: "",
    interval_s: 60, format: "jpeg", width: 0 });
  const [err, setErr] = useState<unknown>();
  const submit = async () => {
    try {
      if (f.mode === "timelapse") {
        const t = await post<Timelapse>("timelapses", { route_id: route.id, name: f.name, interval_s: f.interval_s, format: f.format, width: f.width,
          timezone: Intl.DateTimeFormat().resolvedOptions().timeZone });
        onCreatedTimelapse?.(t);
        onClose();
        return;
      }
      const body: Record<string, unknown> = { route_id: route.id, name: f.name, mode: f.mode, protocol: f.protocol };
      if (f.rendition) body.rendition = f.rendition;
      if (f.mode === "push") Object.assign(body, { url: f.url, ...(f.stream_key ? { stream_key: f.stream_key } : {}) });
      else body.access = f.access;
      const o = await post<Output>("outputs", body);
      onCreated(o);
      onClose();
    } catch (e) { setErr(e); }
  };
  return (
    <Modal title={`New output on ${route.name}`} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" disabled={!f.name} onClick={submit}>Create</button></>}>
      <div className="grid grid-cols-3 gap-2">
        {([["push", "Push to a destination", "YouTube, Twitch, a CDN or another server"], ["pull", "Playback endpoint", "Viewers and players pull from Encoroute"],
          ["timelapse", "Timelapse", "Save a still on an interval, export as video"]] as const).map(([m, l, h]) => (
          <button key={m} type="button" onClick={() => setF({ ...f, mode: m, protocol: m === "push" ? "rtmp" : "whep" })}
            className={`text-left rounded-md border p-2.5 ${f.mode === m ? "border-accent bg-accent/8" : "border-line-2 hover:border-[#3a4457]"}`}>
            <div className="font-medium">{l}</div><div className="text-[11px] text-ink-3 mt-0.5">{h}</div>
          </button>
        ))}
      </div>
      <Field label="Name"><input className="input" autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder={f.mode === "push" ? "YouTube main" : f.mode === "timelapse" ? "Site timelapse" : "Web player"} /></Field>
      {f.mode === "timelapse" ? (
        <>
          <div className="grid grid-cols-3 gap-2">
            <Field label="Every"><select className="input" value={f.interval_s} onChange={(e) => setF({ ...f, interval_s: +e.target.value })}>
              {intervalPresets.map(([v, l]) => <option key={v} value={v}>{l}</option>)}</select></Field>
            <Field label="Format"><select className="input" value={f.format} onChange={(e) => setF({ ...f, format: e.target.value })}>
              <option value="jpeg">JPEG</option><option value="png">PNG</option><option value="webp">WebP</option></select></Field>
            <Field label="Size"><select className="input" value={f.width} onChange={(e) => setF({ ...f, width: +e.target.value })}>
              <option value={0}>Source</option>{[1920, 1280, 854, 640].map((v) => <option key={v} value={v}>{v} wide</option>)}</select></Field>
          </div>
          <div className="text-xs text-ink-3">Stills come straight from the source's keyframes: no video is encoded while capturing. You can set a schedule and retention after creating it.</div>
        </>
      ) : f.mode === "push" ? (
        <>
          <div className="flex flex-wrap gap-1">
            {Object.entries(presets).map(([n, u]) => (
              <button key={n} type="button" className="btn btn-sm" onClick={() => setF({ ...f, name: f.name || n, url: u, protocol: u.split(":")[0] })}>{n}</button>
            ))}
          </div>
          <div className="grid grid-cols-[110px_1fr] gap-2">
            <Field label="Protocol"><select className="input" value={f.protocol} onChange={(e) => setF({ ...f, protocol: e.target.value })}>{pushProtocols.map((p) => <option key={p} value={p}>{p.toUpperCase()}</option>)}</select></Field>
            <Field label="URL"><input className="input mono" value={f.url} onChange={(e) => setF({ ...f, url: e.target.value })} placeholder={`${f.protocol}://host/app`} /></Field>
          </div>
          {f.protocol.startsWith("rtmp") && (
            <Field label="Stream key" hint="Stored encrypted; never shown again.">
              <input className="input mono" type="password" autoComplete="new-password" data-1p-ignore data-lpignore="true" data-bwignore="true" value={f.stream_key} onChange={(e) => setF({ ...f, stream_key: e.target.value })} />
            </Field>
          )}
        </>
      ) : (
        <div className="grid grid-cols-2 gap-2">
          <Field label="Protocol"><select className="input" value={f.protocol} onChange={(e) => setF({ ...f, protocol: e.target.value })}>{pullProtocols.map(([p, l]) => <option key={p} value={p}>{l}</option>)}</select></Field>
          <Field label="Access"><select className="input" value={f.access} onChange={(e) => setF({ ...f, access: e.target.value })}><option value="public">Public</option><option value="token">Signed token</option></select></Field>
        </div>
      )}
      {f.mode !== "timelapse" && profile && profile.renditions.length > 1 && (
        <Field label="Rendition" hint="Which rung of the route's ladder this output carries.">
          <select className="input" value={f.rendition} onChange={(e) => setF({ ...f, rendition: e.target.value })}>
            <option value="">First ({profile.renditions[0].name})</option>
            {profile.renditions.map((r) => <option key={r.name} value={r.name}>{r.name}</option>)}
          </select>
        </Field>
      )}
      <ErrorNote error={err} />
    </Modal>
  );
}
