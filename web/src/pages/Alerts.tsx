import { useState } from "react";
import { Bell, Pencil, Plus, RotateCw, Send, Trash2 } from "lucide-react";
import { del, get, patch, post } from "../api/client";
import type { AlertChannel, AlertRule, Delivery, EventRec, Input, List } from "../api/types";
import { useAuth } from "../lib/auth";
import { useLive } from "../lib/live";
import { ago, dateTime } from "../lib/format";
import { Badge, Empty, ErrorNote, Field, Modal, PageHeader, Toggle, cx, toast, toastError, useAsync, usePoll } from "../components/ui";

const kindLabel: Record<string, string> = { webhook: "Webhook (JSON)", discord: "Discord", slack: "Slack", telegram: "Telegram", email: "Email (SMTP)" };

function ChannelDialog({ ch, onClose, onSaved }: { ch?: AlertChannel; onClose: () => void; onSaved: () => void }) {
  const c = (ch?.config ?? {}) as Record<string, string | number | string[]>;
  const [f, setF] = useState({
    name: ch?.name ?? "", kind: ch?.kind ?? "discord", url: String(c.url ?? ""), chat_id: String(c.chat_id ?? ""),
    host: String(c.host ?? ""), port: Number(c.port ?? 587), from: String(c.from ?? ""), to: ((c.to as string[]) ?? []).join(", "),
    username: String(c.username ?? ""), secret: "", enabled: ch?.enabled ?? true,
  });
  const [err, setErr] = useState<unknown>();
  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setF({ ...f, [k]: e.target.value });
  const save = async () => {
    const config = f.kind === "telegram" ? { chat_id: f.chat_id }
      : f.kind === "email" ? { host: f.host, port: +f.port, from: f.from, to: f.to.split(/[,\s]+/).filter(Boolean), username: f.username }
      : { url: f.url };
    const body: Record<string, unknown> = { name: f.name, config, enabled: f.enabled };
    if (!ch) body.kind = f.kind;
    if (f.secret) body.secret = f.secret;
    try {
      if (ch) await patch(`alerts/channels/${ch.id}`, body); else await post("alerts/channels", body);
      onSaved(); onClose();
    } catch (e) { setErr(e); }
  };
  const secretLabel = f.kind === "telegram" ? "Bot token" : f.kind === "email" ? "SMTP password" : f.kind === "webhook" ? "Signing secret (optional)" : "";
  return (
    <Modal title={ch ? `Edit ${ch.name}` : "New alert channel"} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" onClick={save}>Save</button></>}>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Name"><input className="input" value={f.name} onChange={set("name")} placeholder="Ops Discord" autoFocus /></Field>
        <Field label="Type"><select className="input" value={f.kind} disabled={!!ch} onChange={set("kind")}>
          {Object.entries(kindLabel).map(([k, l]) => <option key={k} value={k}>{l}</option>)}</select></Field>
      </div>
      {["webhook", "discord", "slack"].includes(f.kind) && (
        <Field label={f.kind === "webhook" ? "URL" : "Incoming webhook URL"}
          hint={f.kind === "discord" ? "Server settings → Integrations → Webhooks → Copy URL." : f.kind === "slack" ? "Create an app with Incoming Webhooks and copy the URL." : "Receives a JSON POST per event."}>
          <input className="input mono" value={f.url} onChange={set("url")} placeholder="https://…" />
        </Field>
      )}
      {f.kind === "telegram" && <Field label="Chat ID" hint="The chat or channel id the bot posts to (e.g. -1001234567890)."><input className="input mono" value={f.chat_id} onChange={set("chat_id")} /></Field>}
      {f.kind === "email" && (
        <div className="grid grid-cols-[1fr_90px] gap-3">
          <Field label="SMTP host"><input className="input" value={f.host} onChange={set("host")} placeholder="smtp.example.com" /></Field>
          <Field label="Port"><input className="input" type="number" value={f.port} onChange={set("port")} /></Field>
          <Field label="Username" className="col-span-2"><input className="input" value={f.username} onChange={set("username")} autoComplete="off" /></Field>
          <Field label="From" className="col-span-2"><input className="input" value={f.from} onChange={set("from")} placeholder="alerts@example.com" /></Field>
          <Field label="To" className="col-span-2" hint="Comma-separated addresses."><input className="input" value={f.to} onChange={set("to")} /></Field>
        </div>
      )}
      {secretLabel && (
        <Field label={secretLabel} hint={ch?.has_secret ? "Stored encrypted. Leave blank to keep it." : f.kind === "webhook" ? "Signs each request: X-Encoroute-Signature: t=…,v1=HMAC-SHA256(secret, t.body)" : "Stored encrypted."}>
          <input className="input mono" type="password" autoComplete="new-password" data-1p-ignore data-lpignore="true" data-bwignore="true" value={f.secret} onChange={set("secret")} placeholder={ch?.has_secret ? "••••••••" : ""} />
        </Field>
      )}
      <Toggle checked={f.enabled} onChange={(v) => setF({ ...f, enabled: v })} label="Enabled" />
      <ErrorNote error={err} />
    </Modal>
  );
}

function RuleDialog({ rule, channels, inputs, types, onClose, onSaved }: {
  rule?: AlertRule; channels: AlertChannel[]; inputs: Input[]; types: string[]; onClose: () => void; onSaved: () => void;
}) {
  const [f, setF] = useState({
    name: rule?.name ?? "", event_types: rule?.event_types ?? ["stream.stopped", "stream.failover_triggered", "destination.failed"],
    channel_ids: rule?.channel_ids ?? channels.slice(0, 1).map((c) => c.id), input_ids: rule?.filter?.input_ids ?? [],
    min_severity: rule?.filter?.min_severity ?? "", cooldown_s: rule?.cooldown_s ?? 300, enabled: rule?.enabled ?? true,
  });
  const [err, setErr] = useState<unknown>();
  const toggle = (k: "event_types" | "channel_ids" | "input_ids", v: string) =>
    setF({ ...f, [k]: f[k].includes(v) ? f[k].filter((x) => x !== v) : [...f[k], v] });
  const groups = types.reduce<Record<string, string[]>>((a, t) => ((a[t.split(".")[0]] ??= []).push(t), a), {});
  const save = async () => {
    const body = {
      name: f.name, event_types: f.event_types, channel_ids: f.channel_ids, cooldown_s: +f.cooldown_s, enabled: f.enabled,
      filter: { ...(f.input_ids.length ? { input_ids: f.input_ids } : {}), ...(f.min_severity ? { min_severity: f.min_severity } : {}) },
    };
    try {
      if (rule) await patch(`alerts/rules/${rule.id}`, body); else await post("alerts/rules", body);
      onSaved(); onClose();
    } catch (e) { setErr(e); }
  };
  return (
    <Modal wide title={rule ? `Edit ${rule.name}` : "New alert rule"} onClose={onClose}
      footer={<><button className="btn" onClick={onClose}>Cancel</button><button className="btn btn-primary" onClick={save}>Save</button></>}>
      <Field label="Name"><input className="input" autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder="Stream health" /></Field>
      <div>
        <span className="label">When any of these happen</span>
        <div className="grid grid-cols-3 gap-3 rounded-md border border-line-2 p-3">
          {Object.entries(groups).map(([g, ts]) => (
            <div key={g} className="space-y-1">
              <label className="flex items-center gap-2 text-[11px] uppercase tracking-wider text-ink-3">
                <input type="checkbox" checked={f.event_types.includes(`${g}.*`)} onChange={() => toggle("event_types", `${g}.*`)} /> {g}.*
              </label>
              {ts.map((t) => (
                <label key={t} className={cx("flex items-center gap-2 text-xs mono", f.event_types.includes(`${g}.*`) && "opacity-40")}>
                  <input type="checkbox" checked={f.event_types.includes(t)} onChange={() => toggle("event_types", t)} /> {t.slice(g.length + 1)}
                </label>
              ))}
            </div>
          ))}
        </div>
      </div>
      <div className="grid grid-cols-2 gap-4">
        <div>
          <span className="label">Only for these inputs</span>
          <div className="rounded-md border border-line-2 p-2 max-h-36 overflow-y-auto space-y-1">
            {inputs.map((i) => <label key={i.id} className="flex items-center gap-2 text-xs"><input type="checkbox" checked={f.input_ids.includes(i.id)} onChange={() => toggle("input_ids", i.id)} /> {i.name}</label>)}
            {!f.input_ids.length && <div className="text-[11px] text-ink-3">None ticked: all inputs.</div>}
          </div>
        </div>
        <div className="space-y-3">
          <Field label="Minimum severity"><select className="input" value={f.min_severity} onChange={(e) => setF({ ...f, min_severity: e.target.value })}>
            <option value="">Any</option><option value="warning">Warning and critical</option><option value="critical">Critical only</option></select></Field>
          <Field label="Cooldown" hint="Repeat alerts for the same event and stream are held back for this long.">
            <select className="input" value={f.cooldown_s} onChange={(e) => setF({ ...f, cooldown_s: +e.target.value })}>
              {[[0, "None"], [60, "1 minute"], [300, "5 minutes"], [900, "15 minutes"], [3600, "1 hour"]].map(([v, l]) => <option key={v} value={v}>{l}</option>)}
            </select></Field>
        </div>
      </div>
      <div>
        <span className="label">Send to</span>
        <div className="flex flex-wrap gap-2">
          {channels.map((c) => (
            <button key={c.id} type="button" onClick={() => toggle("channel_ids", c.id)}
              className={cx("btn btn-sm", f.channel_ids.includes(c.id) && "border-accent text-accent bg-accent/10")}>{c.name} · {kindLabel[c.kind].split(" ")[0]}</button>
          ))}
          {!channels.length && <span className="text-xs text-warn">Add a channel first.</span>}
        </div>
      </div>
      <Toggle checked={f.enabled} onChange={(v) => setF({ ...f, enabled: v })} label="Enabled" />
      <ErrorNote error={err} />
    </Modal>
  );
}

const sevTone = { info: "accent", warning: "warn", critical: "bad" } as const;

function EventFeed() {
  const lv = useLive();
  const hist = useAsync(() => get<List<EventRec>>("events?limit=100").then((r) => r.data));
  const seen = new Set(lv.events.map((e) => e.id));
  const events = [...lv.events, ...(hist.data ?? []).filter((e) => !seen.has(e.id))];
  if (!events.length) return <Empty title="No events yet" />;
  return (
    <table className="table">
      <thead><tr><th className="w-44">Time</th><th className="w-24">Severity</th><th>Event</th><th>Details</th></tr></thead>
      <tbody>
        {events.map((e) => {
          const p = typeof e.payload === "string" ? JSON.parse(e.payload) : e.payload;
          return (
            <tr key={e.id}>
              <td className="text-ink-2">{dateTime(e.created_at)}</td>
              <td><Badge tone={sevTone[e.severity]}>{e.severity}</Badge></td>
              <td className="mono">{e.type}</td>
              <td className="text-ink-3 text-xs mono truncate max-w-[480px]">{Object.entries(p ?? {}).map(([k, v]) => `${k}=${typeof v === "object" ? JSON.stringify(v) : v}`).join("  ")}</td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

export default function Alerts() {
  const { can } = useAuth();
  const write = can("alerts:write");
  const [tab, setTab] = useState<"rules" | "channels" | "log" | "events">("rules");
  const channels = useAsync(() => get<List<AlertChannel>>("alerts/channels").then((r) => r.data));
  const rules = useAsync(() => get<List<AlertRule>>("alerts/rules").then((r) => r.data));
  const meta = useAsync(() => get<{ event_types: string[] }>("alerts/event-types"));
  const inputs = useAsync(() => get<List<Input>>("inputs").then((r) => r.data));
  const log = usePoll(() => (tab === "log" ? get<List<Delivery>>("alerts/deliveries?limit=100").then((r) => r.data) : Promise.resolve([] as Delivery[])), 5000, [tab]);
  const [dlg, setDlg] = useState<{ kind: "channel"; ch?: AlertChannel } | { kind: "rule"; rule?: AlertRule } | null>(null);
  const chName = (id: string) => channels.data?.find((c) => c.id === id)?.name ?? "?";
  const test = async (c: AlertChannel) => {
    try {
      const r = await post<{ ok: boolean; error?: string; response_code?: number }>(`alerts/channels/${c.id}/test`);
      toast(r.ok ? `Test sent to ${c.name}` : `Test failed: ${r.error}`, r.ok ? "ok" : "bad");
    } catch (e) { toastError(e); }
  };
  return (
    <div>
      <PageHeader title="Alerts" sub="Send stream events to Discord, Slack, Telegram, email or your own webhook."
        actions={write && (tab === "channels" ? <button className="btn btn-primary" onClick={() => setDlg({ kind: "channel" })}><Plus size={14} /> Channel</button>
          : tab === "rules" ? <button className="btn btn-primary" onClick={() => setDlg({ kind: "rule" })}><Plus size={14} /> Rule</button> : null)} />
      <div className="flex gap-1 px-4 md:px-6 border-b border-line overflow-x-auto">
        {([["rules", "Rules"], ["channels", "Channels"], ["log", "Delivery log"], ["events", "Event feed"]] as const).map(([k, l]) => (
          <button key={k} onClick={() => setTab(k)} className={cx("px-3 h-10 border-b-2 -mb-px whitespace-nowrap", tab === k ? "border-accent text-ink" : "border-transparent text-ink-3 hover:text-ink")}>{l}</button>
        ))}
      </div>
      <ErrorNote error={channels.error || rules.error} />
      {tab === "rules" && (rules.data?.length ? (
        <table className="table">
          <thead><tr><th>Rule</th><th>Events</th><th>Channels</th><th>Cooldown</th><th /></tr></thead>
          <tbody>
            {rules.data.map((r) => (
              <tr key={r.id}>
                <td><div className="flex items-center gap-2">{r.name}{!r.enabled && <Badge>off</Badge>}</div>
                  {r.filter?.input_ids?.length ? <div className="text-[11px] text-ink-3">{r.filter.input_ids.length} input(s)</div> : null}</td>
                <td className="mono text-xs text-ink-2 max-w-md">{r.event_types.join(", ")}</td>
                <td className="text-ink-2">{r.channel_ids.map(chName).join(", ") || <span className="text-warn">none</span>}</td>
                <td className="text-ink-3">{r.cooldown_s ? `${r.cooldown_s / 60} min` : "none"}</td>
                <td className="text-right whitespace-nowrap">{write && <>
                  <button className="btn btn-ghost btn-sm" onClick={() => setDlg({ kind: "rule", rule: r })}><Pencil size={13} /></button>
                  <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm(`Delete rule "${r.name}"?`)) { await del(`alerts/rules/${r.id}`).catch(toastError); rules.reload(); } }}><Trash2 size={13} /></button>
                </>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty icon={<Bell size={28} />} title="No alert rules" action={write && <button className="btn btn-primary" onClick={() => setDlg({ kind: channels.data?.length ? "rule" : "channel" } as never)}>
        <Plus size={14} /> {channels.data?.length ? "Add a rule" : "Add a channel first"}</button>}>A rule picks events (stream offline, failover, destination failed…) and the channels to notify.</Empty>)}
      {tab === "channels" && (channels.data?.length ? (
        <table className="table">
          <thead><tr><th>Channel</th><th>Type</th><th>Target</th><th /></tr></thead>
          <tbody>
            {channels.data.map((c) => (
              <tr key={c.id}>
                <td><div className="flex items-center gap-2">{c.name}{!c.enabled && <Badge>off</Badge>}</div></td>
                <td className="text-ink-2">{kindLabel[c.kind]}</td>
                <td className="mono text-xs text-ink-3 truncate max-w-sm">{c.kind === "email" ? ((c.config.to as string[]) ?? []).join(", ") : c.kind === "telegram" ? `chat ${c.config.chat_id}` : String(c.config.url ?? "").replace(/(https?:\/\/[^/]+\/).*/, "$1…")}</td>
                <td className="text-right whitespace-nowrap">{write && <>
                  <button className="btn btn-sm" onClick={() => test(c)}><Send size={12} /> Test</button>
                  <button className="btn btn-ghost btn-sm" onClick={() => setDlg({ kind: "channel", ch: c })}><Pencil size={13} /></button>
                  <button className="btn btn-ghost btn-sm" onClick={async () => { if (confirm(`Delete channel "${c.name}"?`)) { await del(`alerts/channels/${c.id}`).catch(toastError); channels.reload(); } }}><Trash2 size={13} /></button>
                </>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty icon={<Send size={28} />} title="No channels" action={write && <button className="btn btn-primary" onClick={() => setDlg({ kind: "channel" })}><Plus size={14} /> Add a channel</button>}>Where alerts go.</Empty>)}
      {tab === "log" && (log.data?.length ? (
        <table className="table">
          <thead><tr><th>Queued</th><th>Event</th><th>Channel</th><th>Status</th><th>Attempts</th><th>Result</th><th /></tr></thead>
          <tbody>
            {log.data.map((d) => (
              <tr key={d.id}>
                <td className="text-ink-2">{dateTime(d.created_at)}</td>
                <td className="mono text-xs">{d.event_type}</td>
                <td>{d.channel_name}</td>
                <td><Badge tone={d.status === "sent" ? "live" : d.status === "dead" ? "bad" : "warn"}>{d.status}</Badge></td>
                <td className="mono">{d.attempts}{d.status === "failed" && <span className="text-ink-3 text-[11px]"> · next {ago(d.next_attempt_at).replace(" ago", "")}</span>}</td>
                <td className="text-xs text-ink-3 truncate max-w-xs" title={d.error}>{d.error || (d.response_code ? `HTTP ${d.response_code}` : "")}</td>
                <td className="text-right">{write && d.status !== "sent" && d.status !== "pending" &&
                  <button className="btn btn-sm" onClick={async () => { await post(`alerts/deliveries/${d.id}/resend`).catch(toastError); log.reload(); }}><RotateCw size={12} /> Resend</button>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty title="Nothing sent yet" />)}
      {tab === "events" && <EventFeed />}
      {dlg?.kind === "channel" && <ChannelDialog ch={dlg.ch} onClose={() => setDlg(null)} onSaved={channels.reload} />}
      {dlg?.kind === "rule" && <RuleDialog rule={dlg.rule} channels={channels.data ?? []} inputs={inputs.data ?? []} types={meta.data?.event_types ?? []}
        onClose={() => setDlg(null)} onSaved={rules.reload} />}
    </div>
  );
}
