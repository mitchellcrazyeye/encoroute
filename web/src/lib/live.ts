// One WebSocket for the whole dashboard: live stats per input and the event feed.
import { useEffect, useSyncExternalStore } from "react";
import { post } from "../api/client";
import type { EventRec, Stats } from "../api/types";

type Listener = () => void;

class Live {
  stats = new Map<string, Stats>();
  events: EventRec[] = [];
  connected = false;
  private ws: WebSocket | null = null;
  private wanted = new Set<string>(["events"]);
  private listeners = new Set<Listener>();
  private eventListeners = new Set<(e: EventRec) => void>();
  private version = 0;
  private retry = 1000;
  private stopped = true;

  subscribe = (l: Listener) => {
    this.listeners.add(l);
    return () => this.listeners.delete(l);
  };
  snapshot = () => this.version;
  private emit() {
    this.version++;
    this.listeners.forEach((l) => l());
  }
  onEvent(f: (e: EventRec) => void) {
    this.eventListeners.add(f);
    return () => { this.eventListeners.delete(f); };
  }

  start() {
    if (!this.stopped) return;
    this.stopped = false;
    this.connect();
  }
  stop() {
    this.stopped = true;
    this.ws?.close();
    this.ws = null;
  }

  watch(ids: string[]) {
    const topics = ids.map((id) => `stream:${id}`).filter((t) => !this.wanted.has(t));
    topics.forEach((t) => this.wanted.add(t));
    if (topics.length && this.ws?.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify({ op: "subscribe", topics }));
  }

  private async connect() {
    if (this.stopped) return;
    try {
      const { ticket } = await post<{ ticket: string }>("auth/ws-ticket");
      const proto = location.protocol === "https:" ? "wss" : "ws";
      const ws = new WebSocket(`${proto}://${location.host}/api/v1/ws?ticket=${encodeURIComponent(ticket)}`);
      this.ws = ws;
      ws.onopen = () => {
        this.retry = 1000;
        this.connected = true;
        ws.send(JSON.stringify({ op: "subscribe", topics: [...this.wanted] }));
        this.emit();
      };
      ws.onmessage = (m) => {
        const msg = JSON.parse(m.data);
        if (msg.type === "stats" && msg.topic?.startsWith("stream:")) {
          this.stats.set(msg.topic.slice(7), msg.data);
          this.emit();
        } else if (msg.type === "event") {
          const e = msg.data as EventRec;
          if (typeof e.payload === "string") e.payload = JSON.parse(e.payload);
          this.events = [e, ...this.events].slice(0, 200);
          this.eventListeners.forEach((f) => f(e));
          this.emit();
        }
      };
      ws.onclose = () => {
        this.connected = false;
        this.ws = null;
        this.emit();
        if (!this.stopped) setTimeout(() => this.connect(), (this.retry = Math.min(this.retry * 2, 15000)));
      };
    } catch {
      if (!this.stopped) setTimeout(() => this.connect(), (this.retry = Math.min(this.retry * 2, 15000)));
    }
  }
}

export const live = new Live();

export function useLive() {
  useSyncExternalStore(live.subscribe, live.snapshot);
  return live;
}

export function useStats(inputId: string | undefined, fallback?: Stats): Stats | undefined {
  useSyncExternalStore(live.subscribe, live.snapshot);
  useEffect(() => { if (inputId) live.watch([inputId]); }, [inputId]);
  return (inputId && live.stats.get(inputId)) || fallback;
}
