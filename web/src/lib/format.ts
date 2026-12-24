export function kbps(v?: number) {
  if (!v) return "0 kb/s";
  return v >= 1000 ? `${(v / 1000).toFixed(v >= 10000 ? 0 : 1)} Mb/s` : `${Math.round(v)} kb/s`;
}

export function bytes(n?: number) {
  if (!n) return "0 B";
  const u = ["B", "KB", "MB", "GB", "TB"];
  const i = Math.min(u.length - 1, Math.floor(Math.log(n) / Math.log(1024)));
  return `${(n / 1024 ** i).toFixed(i ? 1 : 0)} ${u[i]}`;
}

export function duration(ms?: number) {
  if (!ms || ms < 0) return "0s";
  const s = Math.floor(ms / 1000);
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = s % 60;
  if (h) return `${h}h ${String(m).padStart(2, "0")}m`;
  if (m) return `${m}m ${String(sec).padStart(2, "0")}s`;
  return `${sec}s`;
}

export function ago(t?: number | null) {
  if (!t) return "never";
  const d = Date.now() - t;
  if (d < 5000) return "just now";
  if (d < 60_000) return `${Math.floor(d / 1000)}s ago`;
  if (d < 3_600_000) return `${Math.floor(d / 60_000)}m ago`;
  if (d < 86_400_000) return `${Math.floor(d / 3_600_000)}h ago`;
  return new Date(t).toLocaleDateString();
}

export function clock(t?: number) {
  return t ? new Date(t).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", second: "2-digit" }) : "";
}

export function dateTime(t?: number | null) {
  return t ? new Date(t).toLocaleString([], { dateStyle: "medium", timeStyle: "short" }) : "—";
}

export function trackSummary(tracks?: { kind: string; codec: string; width?: number; height?: number; channels?: number }[]) {
  if (!tracks?.length) return "";
  return tracks
    .map((t) => (t.kind === "video" ? `${t.codec.toUpperCase()} ${t.width ?? ""}${t.height ? "×" + t.height : ""}` : `${t.codec.toUpperCase()} ${t.channels ?? ""}ch`))
    .join(" · ");
}

/** m:ss (or h:mm:ss) for media positions. */
export function mmss(ms?: number) {
  const s = Math.max(0, Math.floor((ms ?? 0) / 1000));
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = String(s % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${sec}` : `${m}:${sec}`;
}
