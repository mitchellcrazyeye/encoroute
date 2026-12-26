import { useEffect, useState } from "react";
import { NavLink, Outlet, useLocation } from "react-router-dom";
import { Bell, Cpu, Film, KeyRound, LogOut, Menu, Music, Network, PlaySquare, Server, Users, Database, SlidersHorizontal, X } from "lucide-react";
import { useAuth } from "../lib/auth";
import { live, useLive } from "../lib/live";
import { get } from "../api/client";
import { cx, usePoll } from "./ui";

const nav = [
  { to: "/", label: "Signal matrix", icon: Network, scope: "inputs:read", end: true },
  { to: "/library", label: "Media library", icon: Music, scope: "inputs:read" },
  { to: "/media", label: "DVR, clips & recordings", icon: Film, scope: "recordings:read" },
  { to: "/profiles", label: "Transcoding & slates", icon: SlidersHorizontal, scope: "profiles:read" },
  { to: "/players", label: "Embed players", icon: PlaySquare, scope: "outputs:read" },
  { to: "/alerts", label: "Alerts", icon: Bell, scope: "alerts:read" },
  { section: "Admin" },
  { to: "/keys", label: "API keys", icon: KeyRound, scope: "keys:admin" },
  { to: "/storage", label: "Storage", icon: Database, scope: "storage:read" },
  { to: "/users", label: "Users", icon: Users, scope: "users:admin" },
  { to: "/system", label: "System", icon: Server, scope: "system:read" },
] as const;

function EncoderCount() {
  const { data } = usePoll(() => get<{ video_encoders_running: number; data: unknown[] }>("system/encoders"), 5000);
  const n = data?.video_encoders_running ?? 0;
  const p = data?.data.length ?? 0;
  return (
    <NavLink to="/system" className={cx("flex items-center gap-2 rounded-md px-2.5 h-7 text-xs border",
      n ? "border-encode/40 bg-encode/10 text-encode" : "border-line text-ink-2")}
      title="ffmpeg processes running now. Video is only encoded for routes with a transcode profile.">
      <Cpu size={13} />
      <span className="hidden sm:inline">Video encoders running:</span><span className="sm:hidden">Encoders</span> <b className="mono">{n}</b>
      {p > n && <span className="text-ink-3">· {p - n} audio</span>}
    </NavLink>
  );
}

export function Layout() {
  const { user, logout, can } = useAuth();
  const lv = useLive();
  const [menu, setMenu] = useState(false);
  const loc = useLocation();
  useEffect(() => setMenu(false), [loc.pathname]);
  useEffect(() => {
    live.start();
    return () => live.stop();
  }, []);
  return (
    <div className="h-full flex">
      {menu && <div className="fixed inset-0 z-40 bg-black/60 md:hidden" onClick={() => setMenu(false)} />}
      {/* Always shown on bigger screens; a slide-out menu on phones. */}
      <nav className={cx("w-64 md:w-56 shrink-0 border-r border-line bg-panel flex flex-col",
        "fixed inset-y-0 left-0 z-50 transition-transform duration-200 md:static md:translate-x-0 pt-safe md:pt-0 pb-safe md:pb-0",
        menu ? "translate-x-0 shadow-2xl" : "-translate-x-full")}>
        <div className="h-14 flex items-center gap-2.5 px-4 border-b border-line">
          <img src="/favicon.svg" className="h-7 w-7" alt="" />
          <div className="leading-tight flex-1">
            <div className="font-semibold tracking-tight">Encoroute</div>
            <div className="text-[10.5px] text-ink-3 uppercase tracking-wider">by Signal Media</div>
          </div>
          <button className="btn btn-ghost btn-sm md:hidden" onClick={() => setMenu(false)} aria-label="Close menu"><X size={16} /></button>
        </div>
        <div className="flex-1 overflow-y-auto py-2">
          {nav.map((n, i) =>
            "section" in n ? (
              <div key={i} className="px-4 pt-4 pb-1 text-[10.5px] uppercase tracking-wider text-ink-3">{n.section}</div>
            ) : can(n.scope) ? (
              <NavLink key={n.to} to={n.to} end={"end" in n}
                className={({ isActive }) => cx("flex items-center gap-2.5 mx-2 px-2.5 h-11 md:h-8 rounded-md text-[14px] md:text-[13px] text-ink-2 hover:text-ink hover:bg-panel-2",
                  isActive && "bg-panel-2 text-ink")}>
                <n.icon size={15} /> {n.label}
              </NavLink>
            ) : null,
          )}
        </div>
        <div className="border-t border-line p-3 flex items-center gap-2">
          <div className="min-w-0 flex-1">
            <div className="truncate text-xs">{user?.display_name || user?.email}</div>
            <div className="text-[10.5px] text-ink-3 capitalize">{user?.role}</div>
          </div>
          <button className="btn btn-ghost btn-sm" onClick={logout} title="Sign out"><LogOut size={14} /></button>
        </div>
      </nav>
      <div className="flex-1 min-w-0 flex flex-col">
        <header className="shrink-0 border-b border-line pt-safe md:pt-0">
         <div className="h-14 flex items-center justify-end gap-3 px-3 md:px-5">
          <button className="btn btn-ghost md:hidden -ml-1 px-2" onClick={() => setMenu(true)} aria-label="Open menu"><Menu size={20} /></button>
          <img src="/favicon.svg" className="h-6 w-6 md:hidden" alt="" />
          <span className="font-semibold tracking-tight md:hidden">Encoroute</span>
          <span className="flex-1" />
          <span className="flex items-center gap-1.5 text-xs text-ink-3" title="Live telemetry connection">
            <span className={cx("h-1.5 w-1.5 rounded-full", lv.connected ? "bg-live" : "bg-warn")} />
            {lv.connected ? "Live" : "Reconnecting"}
          </span>
          {can("system:read") && <EncoderCount />}
         </div>
        </header>
        <main className="flex-1 min-h-0 overflow-auto relative"><Outlet /></main>
      </div>
    </div>
  );
}
