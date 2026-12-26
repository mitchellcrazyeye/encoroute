import { memo } from "react";
import { Handle, Position, type NodeProps } from "@xyflow/react";
import { Plus, Radio, CircleDot, Film, Repeat, TriangleAlert, Eye, Timer } from "lucide-react";
import type { Input, Output, Route, Profile, Timelapse } from "../../api/types";
import { useStats } from "../../lib/live";
import { ago, kbps, trackSummary } from "../../lib/format";
import { every } from "./TimelapsePanel";
import { Dot, ModeBadge, cx } from "../ui";

export type InputData = { input: Input; selected?: boolean; onAdd: () => void };
export type RouteData = { route: Route; profile?: Profile; live: boolean; onAdd: () => void; audioFrom?: string };
export type OutputData = { output: Output; mode?: string };

function Shell({ children, selected, tone }: { children: React.ReactNode; selected?: boolean; tone?: string }) {
  return (
    <div className={cx("rounded-lg border bg-panel shadow-lg w-[260px] text-[12px] transition-colors",
      selected ? "border-accent ring-2 ring-accent/25" : tone ?? "border-line-2 hover:border-[#3a4457]")}>
      {children}
    </div>
  );
}

export const InputNode = memo(function InputNode({ data, selected }: NodeProps & { data: InputData }) {
  const { input } = data;
  const st = useStats(input.id, input.status);
  const live = !!st?.live;
  const fo = st?.failover;
  const onAir = fo?.armed && fo.on_air !== "primary" ? fo.on_air : undefined;
  const video = st?.tracks?.find((t) => t.kind === "video");
  return (
    <Shell selected={selected} tone={onAir ? "border-warn/60" : undefined}>
      <div className="flex items-center gap-2 px-3 pt-2.5">
        <Dot state={!input.enabled ? "off" : live ? (onAir ? "warn" : "live") : st?.error ? "bad" : "idle"} />
        <div className="font-semibold truncate flex-1">{input.name}</div>
        <span className="chip bg-line text-ink-2">{input.mode === "test" ? "TEST" : input.mode === "file" ? "MEDIA" : (st?.protocol || input.protocol || input.mode).toUpperCase()}</span>
      </div>
      <div className="px-3 pb-2.5 pt-1.5 space-y-1.5">
        {live ? (
          <>
            <div className="flex justify-between text-ink-2 mono text-[11px]">
              <span>{kbps(st?.bitrate_kbps)}</span>
              <span>{st?.fps ? `${st.fps.toFixed(0)} fps` : ""}</span>
              <span>{video ? `${video.width}×${video.height}` : "audio"}</span>
            </div>
            <div className="text-ink-3 text-[10.5px] truncate">{trackSummary(st?.tracks)}</div>
            {st?.playing?.state === "playing" && <div className="text-audio text-[11px] truncate">▶ {st.playing.name}</div>}
          </>
        ) : (
          <div className="text-ink-3 text-[11px] truncate">
            {!input.enabled ? "Stream ended · disabled" : st?.error ? <span className="text-bad">{st.error}</span> :
              input.mode === "file" ? (st?.playing?.state === "finished" ? "Playlist finished" : `${input.media_options?.items.length ?? 0} file${input.media_options?.items.length === 1 ? "" : "s"} · plays when used`)
              : input.mode === "push" ? "Waiting for publisher" : input.on_demand ? "On demand · idle" : "Offline"}
          </div>
        )}
        <div className="flex flex-wrap gap-1 empty:hidden">
          {onAir && <span className="chip bg-warn/15 text-warn"><Repeat size={10} /> On {onAir}</span>}
          {st?.b_frames && <span className="chip bg-line text-ink-2" title="B-frames: WebRTC viewers get LL-HLS instead"><TriangleAlert size={10} /> B-frames</span>}
          {st?.dvr?.running && <span className="chip bg-accent/12 text-accent" title="DVR window"><Film size={10} /> DVR</span>}
          {!!st?.dvr?.recordings?.length && <span className="chip bg-bad/15 text-bad"><CircleDot size={10} /> Rec</span>}
          {(input.backup_input_id || input.slate_id) && !onAir && (input.failover_enabled
            ? <span className="chip bg-line text-ink-3" title="Failover configured">Failover</span>
            : <span className="chip bg-line text-ink-3 line-through" title="Fallback is off: the stream ends when the signal drops">Failover</span>)}
          {!!st?.readers && <span className="chip bg-line text-ink-3"><Eye size={10} /> {st.readers}</span>}
        </div>
      </div>
      <button className="nodrag w-full border-t border-line h-7 text-ink-3 hover:text-ink hover:bg-panel-2 rounded-b-lg flex items-center justify-center gap-1 text-[11px]"
        onClick={(e) => { e.stopPropagation(); data.onAdd(); }}><Plus size={12} /> Route</button>
      <Handle type="source" position={Position.Right} className={live ? "live" : ""} isConnectable={false} />
    </Shell>
  );
});

export const RouteNode = memo(function RouteNode({ data, selected }: NodeProps & { data: RouteData }) {
  const { route, profile } = data;
  const amap = route.audio_map?.tracks?.length;
  return (
    <Shell selected={selected}>
      <Handle type="target" position={Position.Left} className={data.live ? "live" : ""} isConnectable={false} />
      <div className="flex items-center gap-2 px-3 pt-2.5">
        <Radio size={13} className={data.live ? "text-live" : "text-ink-3"} />
        <div className="font-semibold truncate flex-1">{route.name}</div>
        <ModeBadge mode={route.mode} />
      </div>
      <div className="px-3 pb-2.5 pt-1.5 text-[11px] text-ink-3 space-y-0.5">
        <div className="truncate">{profile ? `Profile: ${profile.name} · ${profile.renditions.length} rung${profile.renditions.length === 1 ? "" : "s"}` : "Passthrough"}</div>
        {data.audioFrom && <div className="text-audio truncate">♪ Audio {route.audio_mode === "add" ? "added" : ""} from {data.audioFrom}</div>}
        {!!amap && <div className="text-audio">Audio map: {amap} track{amap === 1 ? "" : "s"}</div>}
        {!route.enabled && <div className="text-warn">Disabled</div>}
      </div>
      <button className="nodrag w-full border-t border-line h-7 text-ink-3 hover:text-ink hover:bg-panel-2 rounded-b-lg flex items-center justify-center gap-1 text-[11px]"
        onClick={(e) => { e.stopPropagation(); data.onAdd(); }}><Plus size={12} /> Output</button>
      <Handle type="source" position={Position.Right} className={data.live ? "live" : ""} isConnectable={false} />
    </Shell>
  );
});

export const stateTone: Record<string, "live" | "warn" | "bad" | "idle" | "off"> = {
  live: "live", ready: "idle", connecting: "warn", retrying: "bad", waiting: "idle", error: "bad", incompatible: "bad", disabled: "off", idle: "idle",
};

export const OutputNode = memo(function OutputNode({ data, selected }: NodeProps & { data: OutputData }) {
  const o = data.output;
  const s = o.status;
  const host = o.mode === "push" && o.url ? (() => { try { return new URL(o.url).host; } catch { return o.url; } })() : undefined;
  const viewers = s?.viewers ?? 0;
  const state = o.mode === "pull" && s?.state === "ready" && viewers > 0 ? "live" : s?.state ?? "idle";
  return (
    <Shell selected={selected} tone={state === "incompatible" || state === "error" ? "border-bad/50" : undefined}>
      <Handle type="target" position={Position.Left} className={state === "live" ? "live" : ""} isConnectable={false} />
      <div className="flex items-center gap-2 px-3 pt-2.5">
        <Dot state={stateTone[state] ?? "idle"} />
        <div className="font-semibold truncate flex-1">{o.name}</div>
        <span className="chip bg-line text-ink-2">{o.protocol.toUpperCase()}</span>
      </div>
      <div className="px-3 pb-2.5 pt-1.5 text-[11px] text-ink-3 space-y-0.5">
        <div className="truncate">
          {o.mode === "push" ? `Push → ${host ?? ""}` : `Pull · ${o.access === "token" ? "token" : "public"}${viewers ? ` · ${viewers} viewer${viewers === 1 ? "" : "s"}` : ""}`}
        </div>
        <div className="flex items-center gap-1.5">
          <span className={cx("capitalize", state === "live" && "text-live", (state === "retrying" || state === "error" || state === "incompatible") && "text-bad")}>{state}</span>
          {s?.plan?.audio_convert && <span className="chip bg-audio/15 text-audio" title="Audio converted for this protocol; video copied">→ {s.plan.audio_convert}</span>}
          {o.rendition && <span className="chip bg-encode/12 text-encode">{o.rendition}</span>}
        </div>
        {s?.error && <div className="text-bad truncate" title={s.error}>{s.error}</div>}
      </div>
    </Shell>
  );
});

export type TimelapseData = { timelapse: Timelapse };

export const TimelapseNode = memo(function TimelapseNode({ data, selected }: NodeProps & { data: TimelapseData }) {
  const t = data.timelapse;
  const s = t.status;
  const tone = !t.enabled ? "off" : s.state === "capturing" ? "live" : s.state === "error" ? "bad" : s.state === "waiting" ? "warn" : "idle";
  return (
    <Shell selected={selected} tone={s.state === "error" ? "border-bad/50" : undefined}>
      <Handle type="target" position={Position.Left} className={s.state === "capturing" ? "live" : ""} isConnectable={false} />
      <div className="flex items-center gap-2 px-3 pt-2.5">
        <Dot state={tone} />
        <div className="font-semibold truncate flex-1">{t.name}</div>
        <span className="chip bg-line text-ink-2"><Timer size={10} /> {t.format.toUpperCase()}</span>
      </div>
      <div className="px-3 pb-2.5 pt-1.5 text-[11px] text-ink-3 space-y-0.5">
        <div className="truncate">Timelapse · {every(t.interval_s)} · {t.frames.count.toLocaleString()} frames</div>
        <div className="flex items-center gap-1.5">
          <span className={cx("capitalize", s.state === "capturing" && "text-live", s.state === "error" && "text-bad", s.state === "waiting" && "text-warn")}>{t.enabled ? s.state : "disabled"}</span>
          {t.frames.last_at && <span>· last {ago(t.frames.last_at)}</span>}
        </div>
        {s.error && <div className={cx("truncate", s.state === "error" ? "text-bad" : "text-warn")} title={s.error}>{s.error}</div>}
      </div>
    </Shell>
  );
});

export const nodeTypes = { input: InputNode, route: RouteNode, output: OutputNode, timelapse: TimelapseNode };
