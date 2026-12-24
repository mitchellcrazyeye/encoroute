// The embeddable player served at /embed/{id}. Plain DOM + the shared Player, no React.
import { Player, type PlayerState } from "./lib/player";

type Config = {
  name: string; tech: string; src: string; autoplay: boolean; muted: boolean;
  branding: { title?: string; accent?: string; logo_url?: string; poster_url?: string; logo_position?: string; show_live_badge?: boolean };
};

const id = location.pathname.split("/").filter(Boolean)[1] ?? "";
const token = new URLSearchParams(location.search).get("token") ?? "";
const root = document.getElementById("player")!;
const css = document.createElement("style");
css.textContent = `
  html,body{margin:0;height:100%;background:#000;font:13px/1.4 system-ui,-apple-system,"Segoe UI",sans-serif;color:#fff;overflow:hidden}
  #player{position:relative;height:100%}
  video{width:100%;height:100%;object-fit:contain;background:#000;display:block}
  .ov{position:absolute;inset:0;display:grid;place-items:center;background-size:cover;background-position:center;pointer-events:none}
  .msg{background:#000a;padding:8px 14px;border-radius:6px;color:#ddd}
  .live{position:absolute;top:12px;left:12px;background:var(--a);color:#000;font-weight:700;font-size:11px;letter-spacing:.06em;padding:3px 8px;border-radius:4px;display:none}
  .title{position:absolute;left:12px;bottom:12px;font-weight:600;text-shadow:0 1px 4px #000c;max-width:70%}
  .logo{position:absolute;max-height:12%;max-width:22%;opacity:.9}
  .tl{top:12px;left:12px}.tr{top:12px;right:12px}.bl{bottom:12px;left:12px}.br{bottom:12px;right:12px}
  .unmute{position:absolute;right:12px;bottom:12px;border:0;border-radius:6px;padding:7px 12px;background:var(--a);color:#000;font-weight:600;cursor:pointer}
`;
document.head.appendChild(css);

async function main() {
  const r = await fetch(`/api/v1/public/embeds/${encodeURIComponent(id)}${token ? `?token=${encodeURIComponent(token)}` : ""}`);
  if (!r.ok) {
    root.innerHTML = `<div class="ov"><div class="msg">${r.status === 401 ? "This player link has expired." : "Player not found."}</div></div>`;
    return;
  }
  const c = (await r.json()) as Config;
  const b = c.branding ?? {};
  document.title = b.title || c.name;
  root.style.setProperty("--a", b.accent || "#38bdf8");
  const video = document.createElement("video");
  video.playsInline = true;
  video.muted = c.muted;
  video.autoplay = c.autoplay;
  video.controls = true;
  root.appendChild(video);
  const ov = document.createElement("div");
  ov.className = "ov";
  if (b.poster_url) ov.style.backgroundImage = `url("${b.poster_url.replace(/"/g, "%22")}")`;
  const msg = document.createElement("div");
  msg.className = "msg";
  msg.textContent = "Connecting…";
  ov.appendChild(msg);
  root.appendChild(ov);
  const live = document.createElement("div");
  live.className = "live";
  live.textContent = "LIVE";
  root.appendChild(live);
  if (b.title) {
    const t = document.createElement("div");
    t.className = "title";
    t.textContent = b.title;
    root.appendChild(t);
  }
  if (b.logo_url) {
    const img = document.createElement("img");
    img.src = b.logo_url;
    img.alt = "";
    img.className = "logo " + ({ "top-left": "tl", "top-right": "tr", "bottom-left": "bl", "bottom-right": "br" }[b.logo_position ?? "top-right"] ?? "tr");
    root.appendChild(img);
  }
  const onState = (s: PlayerState) => {
    const playing = s.status === "playing";
    ov.style.display = playing ? "none" : "grid";
    live.style.display = playing && b.show_live_badge !== false ? "block" : "none";
    msg.textContent = s.status === "connecting" ? "Connecting…" : s.status === "offline" ? "The stream is offline" : "Playback error";
  };
  const start = () => new Player(video, c.tech === "whep" ? { whep: c.src } : { hls: c.src }, onState);
  if (c.autoplay) start();
  else {
    msg.textContent = "Click to play";
    ov.style.pointerEvents = "auto";
    ov.style.cursor = "pointer";
    ov.onclick = () => { ov.onclick = null; ov.style.pointerEvents = "none"; start(); };
  }
}
main();
