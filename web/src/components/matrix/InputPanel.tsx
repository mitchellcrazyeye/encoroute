import { useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { CircleDot, KeyRound, Play, Scissors, Square, Trash2, TriangleAlert } from "lucide-react";
import { del, get, patch, post } from "../../api/client";
import type { Input, Point } from "../../api/types";
import { useAuth } from "../../lib/auth";
import { useStats } from "../../lib/live";
import { duration, kbps } from "../../lib/format";
import { LivePlayer } from "../LivePlayer";
import { Badge, CopyField, Drawer, Field, Section, Spark, Toggle, cx, toast, toastError } from "../ui";
import { useGraphCtx } from "./data";
import { PlaylistSection } from "./Playlist";

function usePreview(id: string, live: boolean) {
  const [p, setP] = useState<{ whep_url: string; llhls_url: string }>();
  useEffect(() => {
    if (!live) return setP(undefined);
    let alive = true;
    get<{ whep_url: string; llhls_url: string }>(`inputs/${id}/preview`).then((x) => alive && setP(x)).catch(() => {});
    return () => { alive = false; };
  }, [id, live]);
  return p;
}

function useHistory(id: string, kbpsNow?: number, fpsNow?: number) {
  const [pts, setPts] = useState<Point[]>([]);
  useEffect(() => {
    get<{ data: Point[] }>(`inputs/${id}/history?seconds=300`).then((r) => setPts(r.data)).catch(() => {});
  }, [id]);
  useEffect(() => {
    if (kbpsNow === undefined) return;
    setPts((p) => [...p.slice(-299), { t: Date.now(), kbps: kbpsNow, fps: fpsNow ?? 0, live: true }]);
  }, [kbpsNow, fpsNow]);
  return pts;
}

function Stat({ label, value, tone }: { label: string; value: React.ReactNode; tone?: string }) {
  return (
    <div className="rounded-md bg-panel-2/60 px-2.5 py-1.5">
      <div className="text-[10px] uppercase tracking-wider text-ink-3">{label}</div>
      <div className={cx("mono text-[12.5px] mt-0.5", tone)}>{value}</div>
    </div>
  );
}

const day = 86400;
const archiveKeeps: [number, string][] = [[day, "1 day"], [2 * day, "2 days"], [4 * day, "4 days"], [7 * day, "1 week"],
  [14 * day, "2 weeks"], [30 * day, "30 days"], [90 * day, "90 days"], [365 * day, "1 year"], [0, "Until I delete it"]];

export function InputPanel({ input, onClose }: { input: Input; onClose: () => void }) {
  const { graph, reload } = useGraphCtx();
  const { can } = useAuth();
  const st = useStats(input.id, input.status);
  const live = !!st?.live;
  // Test patterns and on-demand pulls only start when watched, so opening the preview is what starts them.
  const onDemand = input.enabled && (input.mode === "test" || input.mode === "file" || (input.mode === "pull" && !!input.on_demand));
  const preview = usePreview(input.id, live || onDemand);
  const hist = useHistory(input.id, st?.bitrate_kbps, st?.fps);
  const [form, setForm] = useState(input);
  const [key, setKey] = useState<Input | null>(null);
  const [clipSecs, setClipSecs] = useState(30);
  useEffect(() => setForm(input), [input.id, input.updated_at]); // eslint-disable-line react-hooks/exhaustive-deps
  const dirty = useMemo(() => JSON.stringify(form) !== JSON.stringify(input), [form, input]);
  const write = can("inputs:write");
  const fo = st?.failover;
  const others = graph.inputs.filter((i) => i.id !== input.id);
  const video = st?.tracks?.find((t) => t.kind === "video");
  const audio = st?.tracks?.filter((t) => t.kind === "audio") ?? [];

  const save = async () => {
    try {
      const fields = ["name", "enabled", "on_demand", "source_url", "backup_input_id", "slate_id", "failover_timeout_ms", "restore_after_ms",
        "dvr_enabled", "dvr_window_s", "dvr_archive_storage_id", "dvr_archive_keep_s",
        "record_enabled", "record_format", "record_rotate", "record_storage_id", "record_delete_local"] as const;
      const body: Record<string, unknown> = {};
      for (const k of fields) if (form[k] !== input[k]) body[k] = form[k] ?? "";
      if (input.mode !== "pull") delete body.source_url;
      await patch(`inputs/${input.id}`, body);
      toast("Input saved");
      reload();
    } catch (e) { toastError(e); }
  };
  const hasFallback = !!(input.backup_input_id || input.slate_id);
  const onAir = fo?.armed && fo.on_air !== "primary" ? fo.on_air : undefined; // backup | slate | none
  const endStream = async () => {
    const what = onAir === "slate" ? "The slate goes off air, every" : onAir === "backup" ? "The backup goes off air, every" : "Every";
    if (!confirm(`End the stream from "${input.name}"?\n\n${what} output connected to it closes, so destinations like YouTube see the broadcast end. ` +
      "The input is disabled until you press Start, so the source cannot reconnect by itself.")) return;
    try { await post(`inputs/${input.id}/end`); toast("Stream ended"); reload(); } catch (e) { toastError(e); }
  };
  const start = async () => {
    try { await patch(`inputs/${input.id}`, { enabled: true }); toast("Input enabled: it goes live when the source connects"); reload(); }
    catch (e) { toastError(e); }
  };
  const setFallback = async (on: boolean) => {
    if (!on && onAir && !confirm(`Turn off fallback? The ${onAir} goes off air now and the stream ends, because the signal is down.`)) return;
    try {
      await patch(`inputs/${input.id}`, { failover_enabled: on });
      toast(on ? "Fallback on" : "Fallback off: the stream ends when the signal drops");
      reload();
    } catch (e) { toastError(e); }
  };
  const sw = async (to: string) => {
    try { await post(`inputs/${input.id}/switch`, { to }); toast(to === "auto" ? "Back to automatic" : `Switched to ${to}`); }
    catch (e) { toastError(e); }
  };
  const clip = async () => {
    try {
      await post(`inputs/${input.id}/clip`, { seconds: clipSecs });
      toast(`Clipping the last ${clipSecs} s. It will appear in DVR & clips.`);
    } catch (e) { toastError(e); }
  };
  const record = async (on: boolean) => {
    try {
      if (on) await post(`inputs/${input.id}/recordings`, { trigger: "manual" });
      else for (const id of st?.dvr?.recordings ?? []) await post(`recordings/${id}/stop`);
      toast(on ? "Recording started" : "Recording stopped");
    } catch (e) { toastError(e); }
  };
  const rotate = async () => {
    if (!confirm("Rotate the stream key? The current encoder will be disconnected and must use the new key.")) return;
    try { setKey(await post<Input>(`inputs/${input.id}/rotate-key`)); reload(); } catch (e) { toastError(e); }
  };
  const remove = async () => {
    if (!confirm(`Delete input "${input.name}" with its routes and outputs?`)) return;
    try { await del(`inputs/${input.id}`); onClose(); reload(); } catch (e) { toastError(e); }
  };
  const set = <K extends keyof Input>(k: K, v: Input[K]) => setForm({ ...form, [k]: v });
  const ingest = key?.ingest ?? input.ingest ?? [];

  return (
    <Drawer title={input.name} sub={input.mode === "file" ? `Input · media files · ${input.slug}`
      : `Input · ${input.mode}${input.protocol && input.mode !== "test" ? " · " + input.protocol : ""} · ${input.slug}`} onClose={onClose}
      actions={write && <button className="btn btn-ghost btn-sm text-bad" onClick={remove} title="Delete input"><Trash2 size={14} /></button>}>
      <div className="p-4 pb-3 space-y-3 border-b border-line">
        {(live || onDemand) && preview ? <LivePlayer whep={preview.whep_url} hls={preview.llhls_url} /> : (
          <div className="aspect-video rounded-md bg-black grid place-items-center text-ink-3 text-xs">{input.enabled ? "No signal" : "Input disabled"}</div>
        )}
        <div className="grid grid-cols-4 gap-1.5">
          <Stat label="Bitrate" value={kbps(st?.bitrate_kbps)} />
          <Stat label="FPS" value={st?.fps ? st.fps.toFixed(1) : "—"} />
          <Stat label="GOP" value={st?.gop_ms ? `${(st.gop_ms / 1000).toFixed(1)} s` : "—"} tone={st?.gop_ms && st.gop_ms > 4000 ? "text-warn" : undefined} />
          <Stat label="Uptime" value={st?.since ? duration(Date.now() - st.since) : "—"} />
        </div>
        {write && (onAir || !input.enabled || live) && (
          <div className={cx("flex items-center gap-2 rounded-md border px-2.5 py-2 text-xs",
            onAir ? "border-warn/50 bg-warn/10" : !input.enabled ? "border-line-2 bg-panel-2" : "border-line bg-panel-2")}>
            {onAir ? <TriangleAlert size={14} className="text-warn shrink-0" /> : null}
            <div className="flex-1 min-w-0">
              {onAir ? (
                <><div className="text-warn font-medium">Signal lost · {onAir === "none" ? "nothing" : `${onAir} is`} on air{fo?.since ? ` for ${duration(Date.now() - fo.since)}` : ""}</div>
                  <div className="text-ink-3">Outputs stay connected until the signal returns or you end the stream.</div></>
              ) : !input.enabled ? <div className="text-ink-2">Stream ended. The input is disabled.</div>
                : <div className="text-ink-2">On air{hasFallback && input.failover_enabled ? " · fallback armed" : ""}</div>}
            </div>
            {onAir && hasFallback && <button className="btn btn-sm" onClick={() => setFallback(false)} title="Take the fallback off air and let the stream end; the input stays ready for the signal to return">Turn off fallback</button>}
            {input.enabled
              ? <button className="btn btn-sm text-bad border-bad/40 hover:bg-bad/10" onClick={endStream}><Square size={12} /> End stream</button>
              : <button className="btn btn-sm btn-primary" onClick={start}><Play size={12} /> Start</button>}
          </div>
        )}
        <Spark points={hist.map((p) => p.kbps)} />
        <div className="text-[11.5px] text-ink-2 space-y-0.5">
          {video && <div>Video: <span className="mono">{video.codec.toUpperCase()} {video.width}×{video.height}</span>{st?.b_frames && <span className="text-warn"> · B-frames (WebRTC viewers get LL-HLS)</span>}</div>}
          {audio.map((a, i) => <div key={i}>Audio {i + 1}: <span className="mono">{a.codec.toUpperCase()} {a.channels} ch {a.sample_rate ? `${a.sample_rate / 1000} kHz` : ""}</span></div>)}
          {st?.remote && <div className="text-ink-3">From {st.remote} over {st.protocol}</div>}
          {st?.error && <div className="text-bad">{st.error}</div>}
        </div>
      </div>

      {input.mode === "file" && <PlaylistSection input={input} playing={st?.playing} write={write} onSaved={reload} />}

      {hasFallback && (
        <Section title="Failover" right={fo?.armed && fo.on_air ? <Badge tone={fo.on_air === "primary" ? "live" : "warn"}>On air: {fo.on_air}</Badge> : !input.failover_enabled ? <Badge>Off</Badge> : undefined}>
          {write && <Toggle checked={input.failover_enabled} onChange={setFallback} label="Fallback"
            hint={input.failover_enabled ? "When the signal drops, the backup or slate keeps outputs on air." : "Off: when the signal drops, outputs close and the stream ends. Your backup and slate choices are kept."} />}
          {fo?.reason && fo.on_air !== "primary" && <div className="text-xs text-warn">{fo.reason}</div>}
          {input.failover_enabled && <div className="text-xs text-ink-3">{!fo?.armed ? "Arms when the primary first goes live." : `Slate: ${fo.slate ?? "—"}`}</div>}
          {write && input.failover_enabled && (
            <div className="flex gap-1.5">
              <button className={cx("btn btn-sm flex-1", fo?.manual === "slate" && "btn-primary")} disabled={!input.slate_id} onClick={() => sw("slate")}>Slate</button>
              <button className={cx("btn btn-sm flex-1", fo?.manual === "backup" && "btn-primary")} disabled={!input.backup_input_id} onClick={() => sw("backup")}>Backup</button>
              <button className={cx("btn btn-sm flex-1", !fo?.manual && "btn-primary")} onClick={() => sw("auto")}>Auto</button>
            </div>
          )}
        </Section>
      )}

      {(st?.dvr?.running || input.dvr_enabled) && (
        <Section title="DVR & recording" right={st?.dvr?.running && <span className="text-[11px] text-ink-3">{duration((st.dvr.newest_at ?? 0) - (st.dvr.oldest_at ?? 0))} buffered</span>}>
          <div className="flex gap-1.5">
            <select className="input w-24" value={clipSecs} onChange={(e) => setClipSecs(+e.target.value)}>
              {[10, 30, 60, 120, 300].map((s) => <option key={s} value={s}>{s} s</option>)}
            </select>
            <button className="btn flex-1" disabled={!st?.dvr?.running || !can("clips:write")} onClick={clip}><Scissors size={14} /> Clip last {clipSecs} s</button>
            {st?.dvr?.recordings?.length ? (
              <button className="btn btn-danger" onClick={() => record(false)}><Square size={12} /> Stop</button>
            ) : (
              <button className="btn" disabled={!live || !can("recordings:write")} onClick={() => record(true)}><CircleDot size={14} className="text-bad" /> Record</button>
            )}
          </div>
          <Link to={`/media?input=${input.id}`} className="text-xs text-accent hover:underline">Open the DVR browser →</Link>
        </Section>
      )}

      {input.mode === "push" && (
        <Section title="Ingest" collapsible defaultOpen={!live}
          right={write && <button className="btn btn-sm" onClick={rotate}><KeyRound size={12} /> Rotate key</button>}>
          {key && <div className="text-xs text-warn">New key shown once. Update your encoder now.</div>}
          {ingest.map((u) => (
            <div key={u.protocol + u.url}>
              {u.server ? (
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5">
                  <CopyField label={`${u.protocol} server`} value={u.server} />
                  <CopyField label="Stream key" value={u.stream_key ?? ""} secret={!!key} />
                </div>
              ) : <CopyField label={u.protocol} value={u.url} secret={!!key} />}
              {u.note && <div className="text-[11px] text-ink-3 mt-0.5">{u.note}</div>}
            </div>
          ))}
          {!key && <div className="text-[11px] text-ink-3">The stream key is not stored in readable form. Rotate it to get a new one.</div>}
        </Section>
      )}

      <Section title="Settings" collapsible defaultOpen={false}>
        <fieldset disabled={!write} className="space-y-3">
          <Field label="Name"><input className="input" value={form.name} onChange={(e) => set("name", e.target.value)} /></Field>
          <Toggle checked={form.enabled} onChange={(v) => set("enabled", v)} label="Enabled" />
          {input.mode === "pull" && (
            <>
              <Field label="Source URL"><input className="input mono" value={form.source_url ?? ""} onChange={(e) => set("source_url", e.target.value)} /></Field>
              <Toggle checked={form.on_demand} onChange={(v) => set("on_demand", v)} label="Pull on demand" hint="Connect only while something needs the stream." />
            </>
          )}
          <div className="pt-1 text-[11px] font-semibold uppercase tracking-wider text-ink-2">Failover</div>
          <div className="grid grid-cols-2 gap-2">
            <Field label="Backup input"><select className="input" value={form.backup_input_id ?? ""} onChange={(e) => set("backup_input_id", e.target.value)}>
              <option value="">None</option>{others.map((o) => <option key={o.id} value={o.id}>{o.name}</option>)}</select></Field>
            <Field label="Slate"><select className="input" value={form.slate_id ?? ""} onChange={(e) => set("slate_id", e.target.value)}>
              <option value="">None</option>{graph.slates.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</select></Field>
            <Field label="Trigger after (ms)"><input className="input" type="number" min={300} max={60000} step={100} value={form.failover_timeout_ms} onChange={(e) => set("failover_timeout_ms", +e.target.value)} /></Field>
            <Field label="Restore after (ms)"><input className="input" type="number" min={0} max={600000} step={500} value={form.restore_after_ms} onChange={(e) => set("restore_after_ms", +e.target.value)} /></Field>
          </div>
          <div className="pt-1 text-[11px] font-semibold uppercase tracking-wider text-ink-2">DVR</div>
          <Toggle checked={form.dvr_enabled} onChange={(v) => set("dvr_enabled", v)} label="Rolling DVR buffer" hint="Keeps the last window on disk for scrubbing and clips. No encoding." />
          {form.dvr_enabled && (<>
            <Field label="Window"><select className="input" value={form.dvr_window_s} onChange={(e) => set("dvr_window_s", +e.target.value)}>
              {[[300, "5 minutes"], [1800, "30 minutes"], [3600, "1 hour"], [7200, "2 hours"], [10800, "3 hours"], [21600, "6 hours"], [86400, "24 hours"]].map(([v, l]) => <option key={v} value={v}>{l}</option>)}
            </select></Field>
            <Field label="When footage leaves the window"><select className="input" value={form.dvr_archive_storage_id ?? ""} onChange={(e) => set("dvr_archive_storage_id", e.target.value)}>
              <option value="">Delete it</option>
              {graph.storage.map((s) => <option key={s.id} value={s.id}>Archive it to {s.name}{s.kind === "local" ? " (this server)" : ""}</option>)}
            </select></Field>
            {form.dvr_archive_storage_id && (<>
              <Field label="Keep archived footage for"><select className="input" value={form.dvr_archive_keep_s ?? 0} onChange={(e) => set("dvr_archive_keep_s", +e.target.value)}>
                {archiveKeeps.filter(([v]) => v === 0 || v > form.dvr_window_s).map(([v, l]) => <option key={v} value={v}>{l}</option>)}
              </select></Field>
              <div className="text-[11px] text-ink-3 -mt-1">Uploaded as recorded in 10-minute files, no encoding. Counted from when it was recorded, then deleted from the bucket. Play it back and clip it from the DVR page.</div>
            </>)}
          </>)}
          <Toggle checked={form.record_enabled} onChange={(v) => set("record_enabled", v)} label="Record every session" hint="Continuous recording whenever the input is live (uses the DVR buffer)." />
          {/* These apply to every recording of this input, including ones started with the Record button. */}
          {(
            <div className="grid grid-cols-2 gap-2">
              <Field label="Format"><select className="input" value={form.record_format} onChange={(e) => set("record_format", e.target.value as Input["record_format"])}><option value="fmp4">Fragmented MP4</option><option value="mkv">MKV</option></select></Field>
              <Field label="Split files"><select className="input" value={form.record_rotate} onChange={(e) => set("record_rotate", e.target.value as Input["record_rotate"])}><option value="session">Per session</option><option value="hourly">Hourly</option><option value="size">Every 1 GiB</option></select></Field>
              <Field label="Upload to" className="col-span-2"><select className="input" value={form.record_storage_id ?? ""} onChange={(e) => set("record_storage_id", e.target.value)}>
                <option value="">Keep on this server</option>{graph.storage.filter((s) => s.kind === "s3").map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</select></Field>
              {form.record_storage_id && <Toggle checked={form.record_delete_local} onChange={(v) => set("record_delete_local", v)} label="Delete local copy after upload" />}
            </div>
          )}
          {write && <div className="flex justify-end gap-2 pt-1">
            <button className="btn" disabled={!dirty} onClick={() => setForm(input)}>Reset</button>
            <button className="btn btn-primary" disabled={!dirty} onClick={save}>Save</button>
          </div>}
        </fieldset>
      </Section>
    </Drawer>
  );
}
