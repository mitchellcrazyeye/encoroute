import { upload } from "../api/client";
import type { MediaItem } from "../api/types";
import { toastError } from "../components/ui";

export type Level = MediaItem["level"];

export const LEVELS: { value: Level; label: string; hint: string }[] = [
  { value: "original", label: "Keep as is", hint: "Audio is copied when it's already AAC 48 kHz stereo." },
  { value: "normalize", label: "Even out loudness", hint: "Brings every file to the same loudness (−16 LUFS)." },
  { value: "background", label: "Quieter music bed", hint: "Loudness −24 LUFS: sits under speech." },
];

export const MEDIA_ACCEPT = "video/*,audio/*,.mkv,.flac,.m4a,.mts,.m2ts,.ts";

export type Upload = { key: string; name: string; progress: number; error?: string };

/** Uploads files one after another, reporting progress; resolves with the created items. */
export async function uploadFiles(files: File[], level: Level, onChange: (u: Upload[]) => void): Promise<MediaItem[]> {
  let list: Upload[] = files.map((f, i) => ({ key: `${Date.now()}-${i}`, name: f.name, progress: 0 }));
  const set = (i: number, p: Partial<Upload>) => { list = list.map((u, j) => (j === i ? { ...u, ...p } : u)); onChange(list); };
  onChange(list);
  const out: MediaItem[] = [];
  for (const [i, f] of files.entries()) {
    const form = new FormData();
    form.append("level", level);
    form.append("file", f);
    try {
      out.push(await upload<MediaItem>("media", form, (p) => set(i, { progress: p })));
      set(i, { progress: 1 });
    } catch (e) {
      set(i, { error: String((e as Error).message ?? e) });
      toastError(e);
    }
  }
  setTimeout(() => onChange(list.filter((u) => u.error)), 1500);
  return out;
}

export function prepNote(m: MediaItem) {
  if (m.status !== "ready") return "";
  const conv = [m.video_converted && "video", m.audio_converted && "audio"].filter(Boolean);
  return conv.length ? `${conv.join(" and ")} converted once on upload` : "copied, no re-encoding";
}

export function mediaSummary(m: MediaItem) {
  const parts = [m.kind === "video" && m.width ? `${m.width}×${m.height} ${m.video_codec?.toUpperCase() ?? ""}` : "",
    m.audio_codec ? m.audio_codec.toUpperCase() : ""].filter(Boolean);
  return parts.join(" · ");
}
