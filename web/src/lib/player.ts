// Plays a WHEP or HLS/LL-HLS URL in a <video>. WHEP first; when the server answers that the
// stream cannot go over WebRTC (B-frames, HEVC) and an HLS URL is known, it falls back to LL-HLS.
import type Hls from "hls.js";

export type Tech = "whep" | "hls";
export type PlayerState = { tech?: Tech; status: "connecting" | "playing" | "offline" | "error"; message?: string };

export class Player {
  private pc?: RTCPeerConnection;
  private hls?: Hls;
  private resource?: string;
  private closed = false;
  private retry?: ReturnType<typeof setTimeout>;
  private video: HTMLVideoElement;
  private whep?: string;
  private hlsUrl?: string;
  private emit: (s: PlayerState) => void;
  private lastMsg?: string;

  constructor(video: HTMLVideoElement, src: { whep?: string; hls?: string }, onState: (s: PlayerState) => void) {
    this.video = video;
    this.whep = src.whep;
    this.hlsUrl = src.hls;
    this.emit = onState;
    this.start();
  }

  // Keeps the last problem on screen while retrying, so a failing stream says why.
  private onState(s: PlayerState) {
    if (s.status === "error" || s.status === "offline") this.lastMsg = s.message;
    if (s.status === "playing") this.lastMsg = undefined;
    if (s.status === "connecting" && !s.message && this.lastMsg) s = { ...s, message: this.lastMsg };
    this.emit(s);
  }

  private start() {
    if (this.closed) return;
    if (this.whep) void this.startWHEP();
    else if (this.hlsUrl) void this.startHLS();
  }

  private later(ms = 4000) {
    clearTimeout(this.retry);
    this.retry = setTimeout(() => { this.teardown(); this.start(); }, ms);
  }

  private async startWHEP() {
    this.onState({ tech: "whep", status: "connecting" });
    const pc = new RTCPeerConnection({ bundlePolicy: "max-bundle" });
    this.pc = pc;
    pc.addTransceiver("video", { direction: "recvonly" });
    pc.addTransceiver("audio", { direction: "recvonly" });
    const stream = new MediaStream();
    pc.ontrack = (e) => {
      stream.addTrack(e.track);
      this.video.srcObject = stream;
      this.video.play().catch(() => {});
    };
    let connected = false;
    // WebRTC media needs UDP (or ICE-TCP) to reach the server. Where a network blocks it, the
    // session never connects: fall back to LL-HLS, which goes over HTTPS like the page.
    const toHLS = () => {
      if (this.closed || this.pc !== pc || connected || !this.hlsUrl) return false;
      this.teardown();
      this.whep = undefined;
      void this.startHLS("WebRTC couldn't connect from this network, so this is LL-HLS");
      return true;
    };
    pc.onconnectionstatechange = () => {
      if (pc.connectionState === "connected") { connected = true; this.onState({ tech: "whep", status: "playing" }); }
      if (pc.connectionState === "failed" && toHLS()) return;
      if (pc.connectionState === "failed" || pc.connectionState === "disconnected") {
        this.onState({ tech: "whep", status: "offline", message: "Connection lost, retrying" });
        this.later(2000);
      }
    };
    try {
      await pc.setLocalDescription(await pc.createOffer());
      await new Promise<void>((r) => {
        if (pc.iceGatheringState === "complete") return r();
        const t = setTimeout(r, 1500);
        pc.onicegatheringstatechange = () => { if (pc.iceGatheringState === "complete") { clearTimeout(t); r(); } };
      });
      const res = await fetch(this.whep!, { method: "POST", headers: { "Content-Type": "application/sdp" }, body: pc.localDescription!.sdp });
      if (this.closed) return;
      if (res.status === 201) {
        this.resource = res.headers.get("Location") ?? undefined;
        await pc.setRemoteDescription({ type: "answer", sdp: await res.text() });
        setTimeout(toHLS, 8000);
        return;
      }
      const msg = (await res.text()).trim();
      // Anything but auth or a missing stream: try LL-HLS, which needs no Opus conversion.
      if (this.hlsUrl && res.status !== 401 && res.status !== 403 && res.status !== 404) {
        // The stream can't go over WebRTC as-is; LL-HLS carries it without re-encoding.
        this.teardown();
        this.whep = undefined;
        void this.startHLS(msg);
        return;
      }
      this.onState({ tech: "whep", status: res.status === 503 || res.status === 404 ? "offline" : "error", message: msg || `HTTP ${res.status}` });
      this.later(res.status === 401 ? 30000 : 4000);
    } catch (e) {
      this.onState({ tech: "whep", status: "error", message: String(e) });
      this.later();
    }
  }

  private async startHLS(note?: string) {
    const url = this.hlsUrl!;
    this.onState({ tech: "hls", status: "connecting", message: note });
    const { default: Hls } = await import("hls.js");
    if (this.closed) return;
    if (Hls.isSupported()) {
      const hls = new Hls({ lowLatencyMode: true, liveSyncDurationCount: 2, backBufferLength: 30, manifestLoadingMaxRetry: 2 });
      this.hls = hls;
      hls.on(Hls.Events.MANIFEST_PARSED, () => { this.video.play().catch(() => {}); });
      hls.on(Hls.Events.FRAG_BUFFERED, () => this.onState({ tech: "hls", status: "playing", message: note }));
      hls.on(Hls.Events.ERROR, (_e, d) => {
        if (d.fatal) {
          this.onState({ tech: "hls", status: d.response?.code === 503 || d.response?.code === 404 ? "offline" : "error", message: d.details });
          this.later(5000);
        }
      });
      hls.loadSource(url);
      hls.attachMedia(this.video);
    } else if (this.video.canPlayType("application/vnd.apple.mpegurl")) {
      this.video.src = url;
      this.video.onplaying = () => this.onState({ tech: "hls", status: "playing", message: note });
      this.video.play().catch(() => {});
    } else {
      this.onState({ tech: "hls", status: "error", message: "This browser cannot play HLS" });
    }
  }

  private teardown() {
    if (this.resource) fetch(this.resource, { method: "DELETE" }).catch(() => {});
    this.resource = undefined;
    this.pc?.close();
    this.pc = undefined;
    this.hls?.destroy();
    this.hls = undefined;
    this.video.srcObject = null;
    this.video.removeAttribute("src");
  }

  close() {
    this.closed = true;
    clearTimeout(this.retry);
    this.teardown();
  }
}
