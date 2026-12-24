// Fetch wrapper: bearer access token in memory, renewed through the HttpOnly refresh cookie.
import type { Session } from "./types";

export class ApiError extends Error {
  status: number;
  constructor(status: number, message: string) {
    super(message);
    this.status = status;
  }
}

let token: string | null = null;
let refreshing: Promise<Session | null> | null = null;
let onLogout: (() => void) | null = null;

export function setToken(t: string | null) { token = t; }
export function onSessionEnd(f: () => void) { onLogout = f; }

export async function refreshSession(): Promise<Session | null> {
  refreshing ??= (async () => {
    try {
      const r = await fetch("/api/v1/auth/refresh", { method: "POST", credentials: "same-origin" });
      if (!r.ok) return null;
      const s = (await r.json()) as Session;
      token = s.access_token;
      return s;
    } finally {
      setTimeout(() => (refreshing = null), 0);
    }
  })();
  return refreshing;
}

async function problem(r: Response): Promise<ApiError> {
  let msg = `${r.status} ${r.statusText}`;
  try {
    const p = await r.json();
    msg = p.detail || p.title || msg;
  } catch { /* not JSON */ }
  return new ApiError(r.status, msg);
}

export async function api<T = unknown>(path: string, init: RequestInit & { json?: unknown } = {}, retry = true): Promise<T> {
  const headers = new Headers(init.headers);
  if (token) headers.set("Authorization", `Bearer ${token}`);
  let body = init.body;
  if (init.json !== undefined) {
    headers.set("Content-Type", "application/json");
    body = JSON.stringify(init.json);
  }
  const r = await fetch(path.startsWith("/") ? path : `/api/v1/${path}`, { ...init, headers, body, credentials: "same-origin" });
  if (r.status === 401 && retry) {
    const s = await refreshSession();
    if (s) return api<T>(path, init, false);
    onLogout?.();
  }
  if (!r.ok) throw await problem(r);
  if (r.status === 204) return undefined as T;
  const ct = r.headers.get("Content-Type") ?? "";
  return (ct.includes("json") ? r.json() : r.text()) as Promise<T>;
}

export const get = <T,>(p: string) => api<T>(p);
export const post = <T,>(p: string, json?: unknown) => api<T>(p, { method: "POST", json });
export const patch = <T,>(p: string, json: unknown) => api<T>(p, { method: "PATCH", json });
export const del = (p: string) => api<void>(p, { method: "DELETE" });

/** Starts a download: the server returns a short-lived signed link (or an S3 URL). */
export async function download(path: string) {
  const { url } = await get<{ url: string }>(`${path}?link=1`);
  const a = document.createElement("a");
  a.href = url;
  a.rel = "noopener";
  a.click();
}

/** Uploads multipart form data with progress (fetch can't report upload progress). */
export function upload<T>(path: string, form: FormData, onProgress?: (fraction: number) => void, retry = true): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open("POST", path.startsWith("/") ? path : `/api/v1/${path}`);
    x.withCredentials = true;
    if (token) x.setRequestHeader("Authorization", `Bearer ${token}`);
    x.upload.onprogress = (e) => { if (e.lengthComputable) onProgress?.(e.loaded / e.total); };
    x.onerror = () => reject(new ApiError(0, "upload failed: connection lost"));
    x.onload = async () => {
      if (x.status === 401 && retry) {
        const s = await refreshSession();
        if (s) { upload<T>(path, form, onProgress, false).then(resolve, reject); return; }
        onLogout?.();
      }
      let body: { detail?: string; title?: string } & Record<string, unknown> = {};
      try { body = JSON.parse(x.responseText); } catch { /* not JSON */ }
      if (x.status < 200 || x.status >= 300) reject(new ApiError(x.status, body.detail || body.title || `${x.status} ${x.statusText}`));
      else resolve(body as T);
    };
    x.send(form);
  });
}
