import { ChevronRight, CircleDot, Film, Plus, Radio, Repeat, Timer } from "lucide-react";
import type { Input, Output, Route, Timelapse } from "../../api/types";
import { useStats } from "../../lib/live";
import { ago, kbps } from "../../lib/format";
import { Dot, ModeBadge, cx } from "../ui";
import type { Graph } from "./data";
import { stateTone } from "./nodes";
import { every } from "./TimelapsePanel";

export type MobileSel = { kind: "input" | "route" | "output" | "timelapse"; id: string };

type Props = {
  graph: Graph; write: boolean;
  onSelect: (s: MobileSel) => void; onAddRoute: (i: Input) => void; onAddOutput: (r: Route) => void;
};

/** The signal matrix as a list for phones: each input, its routes, and their destinations. */
export function MobileList({ graph, write, onSelect, onAddRoute, onAddOutput }: Props) {
  return (
    <div className="space-y-3 px-3 pt-3 pb-8">
      {graph.inputs.map((i) => (
        <InputCard key={i.id} input={i} graph={graph} write={write} onSelect={onSelect} onAddRoute={onAddRoute} onAddOutput={onAddOutput} />
      ))}
    </div>
  );
}

function InputCard({ input, graph, write, onSelect, onAddRoute, onAddOutput }: Props & { input: Input }) {
  const st = useStats(input.id, input.status);
  const live = !!st?.live;
  const fo = st?.failover;
  const onAir = fo?.armed && fo.on_air !== "primary" ? fo.on_air : undefined;
  const video = st?.tracks?.find((t) => t.kind === "video");
  const routes = graph.routes.filter((r) => r.input_id === input.id);
  const feeds = graph.routes.filter((r) => r.audio_input_id === input.id && r.input_id !== input.id);
  const kind = input.mode === "test" ? "TEST" : input.mode === "file" ? "MEDIA" : (st?.protocol || input.protocol || input.mode).toUpperCase();
  return (
    <div className={cx("card overflow-hidden", onAir && "border-warn/60")}>
      <button className="w-full text-left px-3.5 pt-3 pb-2.5 active:bg-panel-2" onClick={() => onSelect({ kind: "input", id: input.id })}>
        <div className="flex items-center gap-2">
          <Dot state={!input.enabled ? "off" : live ? (onAir ? "warn" : "live") : st?.error ? "bad" : "idle"} />
          <span className="font-semibold text-[15px] truncate flex-1">{input.name}</span>
          <span className="chip bg-line text-ink-2">{kind}</span>
          <ChevronRight size={16} className="text-ink-3 -mr-1" />
        </div>
        <div className="mt-1 text-[12.5px] text-ink-2">
          {live ? (
            <span className="mono">{kbps(st?.bitrate_kbps)}{st?.fps ? ` · ${st.fps.toFixed(0)} fps` : ""}{video ? ` · ${video.width}×${video.height}` : " · audio"}</span>
          ) : !input.enabled ? <span className="text-ink-3">Stream ended · disabled</span>
            : st?.error ? <span className="text-bad line-clamp-2">{st.error}</span>
            : <span className="text-ink-3">{input.mode === "file" ? (st?.playing?.state === "finished" ? "Playlist finished" : "Plays when used")
              : input.mode === "push" ? "Waiting for publisher" : input.on_demand ? "On demand · idle" : "Offline"}</span>}
        </div>
        {st?.playing?.state === "playing" && <div className="text-audio text-[12.5px] truncate mt-0.5">▶ {st.playing.name}</div>}
        <div className="flex flex-wrap gap-1 mt-1.5 empty:hidden">
          {onAir && <span className="chip bg-warn/15 text-warn"><Repeat size={10} /> On {onAir}</span>}
          {st?.dvr?.running && <span className="chip bg-accent/12 text-accent"><Film size={10} /> DVR</span>}
          {!!st?.dvr?.recordings?.length && <span className="chip bg-bad/15 text-bad"><CircleDot size={10} /> Rec</span>}
          {feeds.map((r) => <span key={r.id} className="chip bg-audio/15 text-audio normal-case">♪ Audio for {r.name}</span>)}
        </div>
      </button>
      {routes.map((r) => <RouteRow key={r.id} route={r} live={live} graph={graph} write={write} onSelect={onSelect} onAddOutput={onAddOutput} />)}
      {write && (
        <button className="w-full border-t border-line h-10 text-ink-3 active:bg-panel-2 flex items-center justify-center gap-1.5 text-[13px]"
          onClick={() => onAddRoute(input)}><Plus size={14} /> Route</button>
      )}
    </div>
  );
}

function RouteRow({ route, live, graph, write, onSelect, onAddOutput }: {
  route: Route; live: boolean; graph: Graph; write: boolean; onSelect: (s: MobileSel) => void; onAddOutput: (r: Route) => void;
}) {
  const profile = graph.profiles.find((p) => p.id === route.profile_id);
  const audioFrom = route.audio_input_id ? graph.inputs.find((i) => i.id === route.audio_input_id)?.name : undefined;
  const outs = graph.outputs.filter((o) => o.route_id === route.id);
  const tls = graph.timelapses.filter((t) => t.route_id === route.id);
  return (
    <div className="border-t border-line bg-bg/40">
      <button className="w-full text-left flex items-center gap-2 px-3.5 py-2.5 active:bg-panel-2" onClick={() => onSelect({ kind: "route", id: route.id })}>
        <Radio size={14} className={live && route.enabled ? "text-live" : "text-ink-3"} />
        <span className="min-w-0 flex-1">
          <span className="block font-medium truncate">{route.name}</span>
          <span className="block text-[12px] text-ink-3 truncate">
            {profile ? profile.name : "Passthrough"}
            {audioFrom && <span className="text-audio"> · ♪ {route.audio_mode === "add" ? "adds" : "audio from"} {audioFrom}</span>}
            {!route.enabled && <span className="text-warn"> · Disabled</span>}
          </span>
        </span>
        <ModeBadge mode={route.mode} />
        <ChevronRight size={16} className="text-ink-3 -mr-1" />
      </button>
      <div className="pl-6 pr-1 pb-1.5 space-y-0.5 empty:hidden">
        {outs.map((o) => <OutputRow key={o.id} o={o} onSelect={onSelect} />)}
        {tls.map((t) => <TimelapseRow key={t.id} t={t} onSelect={onSelect} />)}
        {write && (
          <button className="w-full text-left flex items-center gap-2 px-2.5 h-9 rounded-md text-[12.5px] text-ink-3 active:bg-panel-2"
            onClick={() => onAddOutput(route)}><Plus size={13} /> Output</button>
        )}
      </div>
    </div>
  );
}

function OutputRow({ o, onSelect }: { o: Output; onSelect: (s: MobileSel) => void }) {
  const s = o.status;
  const viewers = s?.viewers ?? 0;
  const state = o.mode === "pull" && s?.state === "ready" && viewers > 0 ? "live" : s?.state ?? "idle";
  const bad = state === "retrying" || state === "error" || state === "incompatible";
  return (
    <button className="w-full text-left flex items-center gap-2.5 px-2.5 py-2 rounded-md active:bg-panel-2" onClick={() => onSelect({ kind: "output", id: o.id })}>
      <Dot state={stateTone[state] ?? "idle"} />
      <span className="min-w-0 flex-1">
        <span className="block truncate">{o.name}</span>
        {bad && s?.error ? <span className="block text-[12px] text-bad truncate">{s.error}</span>
          : <span className="block text-[12px] text-ink-3 truncate">
            <span className={cx("capitalize", state === "live" && "text-live", bad && "text-bad")}>{state}</span>
            {o.mode === "pull" && viewers > 0 && ` · ${viewers} viewer${viewers === 1 ? "" : "s"}`}
          </span>}
      </span>
      <span className="chip bg-line text-ink-2">{o.protocol.toUpperCase()}</span>
    </button>
  );
}

function TimelapseRow({ t, onSelect }: { t: Timelapse; onSelect: (s: MobileSel) => void }) {
  const s = t.status;
  const tone = !t.enabled ? "off" : s.state === "capturing" ? "live" : s.state === "error" ? "bad" : s.state === "waiting" ? "warn" : "idle";
  return (
    <button className="w-full text-left flex items-center gap-2.5 px-2.5 py-2 rounded-md active:bg-panel-2" onClick={() => onSelect({ kind: "timelapse", id: t.id })}>
      <Dot state={tone} />
      <span className="min-w-0 flex-1">
        <span className="block truncate">{t.name}</span>
        <span className="block text-[12px] text-ink-3 truncate">
          <span className={cx("capitalize", s.state === "capturing" && "text-live", s.state === "error" && "text-bad")}>{t.enabled ? s.state || "idle" : "disabled"}</span>
          {" · "}{every(t.interval_s)}{t.frames.last_at ? ` · last ${ago(t.frames.last_at)}` : ""}
        </span>
      </span>
      <span className="chip bg-line text-ink-2"><Timer size={10} /> {t.format.toUpperCase()}</span>
    </button>
  );
}
