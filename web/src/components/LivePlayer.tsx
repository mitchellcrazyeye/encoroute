import { useEffect, useRef, useState } from "react";
import { Volume2, VolumeX, Maximize } from "lucide-react";
import { Player, type PlayerState } from "../lib/player";
import { cx } from "./ui";

export function LivePlayer({ whep, hls, className, autoPlay = true }: { whep?: string; hls?: string; className?: string; autoPlay?: boolean }) {
  const ref = useRef<HTMLVideoElement>(null);
  const [st, setSt] = useState<PlayerState>({ status: "connecting" });
  const [muted, setMuted] = useState(true);
  useEffect(() => {
    if (!ref.current || !autoPlay || (!whep && !hls)) return;
    const p = new Player(ref.current, { whep, hls }, setSt);
    return () => p.close();
  }, [whep, hls, autoPlay]);
  return (
    <div className={cx("relative bg-black rounded-md overflow-hidden aspect-video group", className)}>
      <video ref={ref} muted={muted} playsInline autoPlay className="w-full h-full object-contain" />
      {st.status !== "playing" && (
        <div className="absolute inset-0 grid place-items-center text-center p-4">
          <div>
            <div className="text-ink-2 text-xs">{st.status === "connecting" ? (st.message ? "Retrying…" : "Connecting…") : st.status === "offline" ? "No signal" : "Playback error"}</div>
            {st.message && <div className="text-ink-3 text-[11px] mt-1 max-w-xs">{st.message}</div>}
          </div>
        </div>
      )}
      <div className="absolute top-2 left-2 flex gap-1">
        {st.status === "playing" && <span className="chip bg-bad text-white">● Live</span>}
        {st.tech && <span className="chip bg-black/60 text-ink-2">{st.tech === "whep" ? "WebRTC" : "LL-HLS"}</span>}
      </div>
      <div className="absolute bottom-2 right-2 flex gap-1 opacity-0 group-hover:opacity-100 transition-opacity">
        <button className="btn btn-sm bg-black/60 border-transparent" onClick={() => setMuted(!muted)} title={muted ? "Unmute" : "Mute"}>
          {muted ? <VolumeX size={14} /> : <Volume2 size={14} />}
        </button>
        <button className="btn btn-sm bg-black/60 border-transparent" onClick={() => ref.current?.requestFullscreen()} title="Full screen"><Maximize size={14} /></button>
      </div>
      {st.tech === "hls" && st.message && st.status === "playing" && (
        <div className="absolute bottom-2 left-2 right-16 text-[10.5px] text-ink-3 truncate" title={st.message}>WebRTC unavailable: {st.message}</div>
      )}
    </div>
  );
}
