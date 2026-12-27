// API shapes used by the dashboard. They mirror api/openapi.yaml (v0.5).

export type List<T> = { data: T[]; next_cursor?: string };

export type User = {
  id: string; email: string; display_name: string; role: "owner" | "admin" | "operator" | "viewer";
  disabled: boolean; last_login_at: number | null; created_at: number;
};

export type Session = { access_token: string; expires_in: number; user: User; scopes: string[] };

export type TrackInfo = {
  index: number; kind: "video" | "audio"; codec: string; width?: number; height?: number;
  sample_rate?: number; channels?: number; [k: string]: unknown;
};

export type FailoverStatus = {
  armed: boolean; on_air: "primary" | "backup" | "slate" | "none"; manual?: "slate" | "backup";
  reason?: string; since?: number; slate?: string;
};

export type DVRStatus = {
  enabled: boolean; running: boolean; window_s: number; segments: number; oldest_at?: number; newest_at?: number;
  bytes: number; recordings?: string[]; error?: string;
};

export type Stats = {
  live: boolean; since?: number; protocol?: string; remote?: string; tracks: TrackInfo[]; bitrate_kbps: number;
  fps: number; gop_ms?: number; b_frames: boolean; readers: number; demand: number; pulling: boolean;
  error?: string; error_at?: number; on_air?: string; failover?: FailoverStatus; dvr?: DVRStatus;
  playing?: PlayStatus;
};

/** What a file input is playing. */
export type PlayStatus = {
  state: "playing" | "finished" | "waiting" | "stopped"; index: number; count: number; media_id?: string; name?: string;
  position_ms: number; duration_ms: number; error?: string;
};

export type MediaOptions = {
  items: string[]; start: "restart" | "resume" | "live"; at_end: "loop" | "stop"; shuffle: boolean;
};

/** An uploaded file in the media library. */
export type MediaItem = {
  id: string; name: string; kind: "video" | "audio"; status: "processing" | "ready" | "failed"; error?: string;
  original_name: string; original_bytes: number; level: "original" | "normalize" | "background"; bytes: number;
  duration_ms: number; width?: number; height?: number; video_codec?: string; audio_codec?: string;
  video_converted: boolean; audio_converted: boolean; created_at: number; updated_at: number;
  progress?: number; file_url?: string; thumb_url?: string; used_by: { input_id: string; name: string }[];
};

export type IngestURL = { protocol: string; url: string; server?: string; stream_key?: string; note?: string };

export type UIPos = { x: number; y: number };

export type Input = {
  id: string; name: string; slug: string; mode: "push" | "pull" | "test" | "file"; protocol?: string; source_url?: string;
  media_options?: MediaOptions;
  srt_mode?: string; srt_latency_ms?: number; test_options?: Record<string, unknown>; enabled: boolean;
  on_demand: boolean; on_demand_start_timeout_ms: number; on_demand_close_after_ms: number;
  backup_input_id?: string; slate_id?: string; failover_enabled: boolean; failover_timeout_ms: number; restore_after_ms: number;
  dvr_enabled: boolean; dvr_window_s: number; record_enabled: boolean; record_format: "fmp4" | "mkv";
  record_rotate: "session" | "hourly" | "size"; record_storage_id?: string; record_delete_local: boolean;
  dvr_archive_storage_id?: string; dvr_archive_keep_s: number;
  tags: string[]; ui_position?: UIPos; created_at: number; updated_at: number;
  has_source_secret?: boolean; stream_key?: string; stream_key_prefix?: string; ingest?: IngestURL[]; status?: Stats;
};

export type AudioChannel = { src_track: number; src_ch: number; gain_db?: number };
export type AudioTrack = {
  name?: string; codec?: string; bitrate?: number; sample_rate?: number; layout?: string; channels: AudioChannel[];
};
export type AudioMap = { tracks: AudioTrack[]; loudnorm?: boolean };

export type Route = {
  id: string; input_id: string; name: string; profile_id?: string; audio_map?: AudioMap | null; enabled: boolean;
  audio_input_id?: string; audio_mode: "replace" | "add";
  ui_position?: UIPos; created_at: number; updated_at: number; mode?: "copy" | "audio" | "transcode";
};

export type Plan = {
  mode: "copy" | "audio" | "transcode"; audio_convert?: string; processors?: string[]; notes?: string[];
  incompatible?: string; suggest?: string;
};

export type OutputStatus = {
  state: string; error?: string; since?: number; attempts?: number; viewers?: number; plan?: Plan;
};

export type PlaybackURL = { protocol: string; url: string; note?: string };

export type Output = {
  id: string; route_id: string; rendition?: string; name: string; mode: "push" | "pull"; protocol: string;
  url?: string; srt_mode?: string; access: "public" | "token"; enabled: boolean; reconnect_max_s: number;
  ui_position?: UIPos; created_at: number; updated_at: number; has_stream_key?: boolean; stream_key_hint?: string; has_srt_passphrase?: boolean;
  status?: OutputStatus; playback?: PlaybackURL[];
};

export type Rendition = {
  id?: string; name: string; video_codec: "copy" | "h264" | "h265"; width?: number; height?: number;
  scale_mode?: string; fps?: string; fps_mode?: string; rate_control?: string; bitrate?: number; max_bitrate?: number;
  gop_seconds?: number; b_frames?: number; preset?: string; h264_profile?: string;
};

export type Profile = {
  id: string; name: string; hw_accel: string; audio_codec?: string; audio_bitrate?: number; audio_rate?: number;
  loudnorm?: boolean; renditions: Rendition[]; created_at?: number; updated_at?: number;
};

export type Slate = {
  id: string; name: string; kind: "image" | "video"; audio: string; duration_ms?: number; is_builtin: boolean;
  conformed?: string[];
};

export type Clip = {
  id: string; input_id: string; seconds: number; end_offset: number; precise: boolean; destination: string;
  status: "pending" | "processing" | "ready" | "failed"; range_start_at?: number; range_end_at?: number;
  has_local?: boolean; storage_id?: string; object_key?: string; bytes?: number; error?: string;
  created_at: number; completed_at?: number; title?: string; desk_id?: string;
};

export type ClipDesk = {
  id: string; input_id: string; name: string; url: string; allow_archive: boolean; allow_precise: boolean;
  max_clip_s: number; expires_at?: number; expired: boolean; created_at: number; last_used_at?: number;
};

export type RecordingFile = {
  id: string; seq: number; has_local: boolean; storage_id?: string; object_key?: string; start_at: number;
  duration_ms: number; bytes: number;
};

export type Recording = {
  id: string; input_id: string; trigger: string; status: "recording" | "finalizing" | "complete" | "failed";
  format: string; started_at: number; ended_at?: number; duration_ms?: number; bytes?: number; error?: string;
  files?: RecordingFile[];
};

export type StorageTarget = {
  id: string; name: string; kind: "local" | "s3"; endpoint?: string; region?: string; bucket?: string;
  path_prefix: string; force_path_style: boolean; access_key_hint?: string; has_secret_key: boolean;
  public_base_url?: string; is_default: boolean;
};

export type APIKey = {
  id: string; name: string; environment: "live" | "test"; prefix: string; scopes: string[]; allowed_cidrs: string[];
  expires_at: number | null; last_used_at: number | null; last_used_ip: string | null; revoked_at: number | null;
  created_at: number;
};

export type Scope = { name: string; description: string };

export type EventRec = {
  id: string; type: string; severity: "info" | "warning" | "critical"; entity_type?: string; entity_id?: string;
  payload: Record<string, unknown>; created_at: number;
};

export type AlertChannel = {
  id: string; name: string; kind: "webhook" | "discord" | "slack" | "telegram" | "email";
  config: Record<string, unknown>; enabled: boolean; has_secret: boolean; created_at: number;
};

export type AlertRule = {
  id: string; name: string; event_types: string[]; filter?: { input_ids?: string[]; min_severity?: string } | null;
  cooldown_s: number; enabled: boolean; channel_ids: string[];
};

export type Delivery = {
  id: string; event_id: string; event_type?: string; rule_id?: string; channel_id: string; channel_name?: string;
  status: "pending" | "sent" | "failed" | "dead"; attempts: number; next_attempt_at: number; response_code?: number;
  error?: string; created_at: number; updated_at: number;
};

export type Embed = {
  id: string; output_id: string; name: string; tech: string;
  branding?: { title?: string; accent?: string; logo_url?: string; poster_url?: string; logo_position?: string; show_live_badge?: boolean };
  allowed_origins: string[]; require_token: boolean; autoplay: boolean; muted: boolean; url: string; iframe_html: string;
};

export type ProcessorInfo = {
  key: string; source: string; profile?: string; video_encode: boolean; reason: string; state: string; error?: string;
  since?: number; speed?: number; restarts: number; consumers: number; used_by?: string[];
};

export type Point = { t: number; kbps: number; fps: number; live: boolean };

export type TimelapseStatus = {
  state: "capturing" | "waiting" | "scheduled" | "disabled" | "error"; error?: string; last_capture_at?: number;
  next_capture_at?: number; effective_interval_s?: number; session_frames: number;
};
export type FrameStats = { count: number; bytes: number; first_at?: number; last_at?: number; last_id?: number };
export type Timelapse = {
  id: string; route_id: string; name: string; enabled: boolean; interval_s: number; format: "jpeg" | "png" | "webp";
  quality: number; width: number; start_at?: number; end_at?: number; day_start?: string; day_end?: string; timezone: string;
  keep_days: number; ui_position?: UIPos; created_at: number; updated_at: number; status: TimelapseStatus; frames: FrameStats;
};
export type TimelapseFrame = { id: number; captured_at: number; bytes: number; width: number; height: number };
export type FrameList = { data: TimelapseFrame[]; count: number; stats: FrameStats; token: string; image_url: string; expires_at: number };
export type ExportSettings = {
  from?: number; to?: number; format: "mp4" | "webm" | "gif" | "zip"; fps?: number; duration_s?: number; step?: number;
  width?: number; quality?: "high" | "medium" | "small"; deflicker?: boolean; destination?: "local" | "s3" | "both"; storage_id?: string;
};
export type TimelapseExport = {
  id: string; timelapse_id: string; settings: ExportSettings; status: "pending" | "processing" | "ready" | "failed";
  progress: number; frames: number; duration_s: number; has_local: boolean; storage_id?: string; object_key?: string;
  bytes?: number; error?: string; created_at: number; completed_at?: number;
};

export type StorageUsage = {
  disk: { total: number; free: number; used: number } | null;
  local: { bytes: number; scanned_at: number; categories: { key: string; label: string; bytes: number; files: number }[] };
  targets: {
    id: string; name: string; kind: "local" | "s3"; location: string; bytes: number; objects: number;
    groups: { name: string; bytes: number; objects: number }[]; truncated?: boolean; error?: string; scanned_at: number;
  }[];
};

export type DVRArchiveSpan = { start_at: number; end_at: number; bytes: number };
export type DVRArchiveInfo = {
  archive: { input_id: string; input_name: string; chunks: number; bytes: number; pending: number; failed: number;
    oldest_at?: number; newest_at?: number; spans: DVRArchiveSpan[] };
  storage_id?: string; storage_name?: string; keep_s?: number; window_s?: number; playlist_url?: string; expires_at?: number;
};
