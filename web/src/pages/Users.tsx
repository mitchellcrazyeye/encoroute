import { useState } from "react";
import { Plus, Users as UsersIcon } from "lucide-react";
import { get, patch, post } from "../api/client";
import type { List, User } from "../api/types";
import { useAuth } from "../lib/auth";
import { ago } from "../lib/format";
import { Badge, Empty, ErrorNote, Field, Modal, PageHeader, toastError, useAsync } from "../components/ui";

const roleHint: Record<string, string> = {
  admin: "Everything except managing owners", operator: "Run streams: inputs, routes, outputs, clips, recordings", viewer: "Read only",
};

export default function Users() {
  const { user: me } = useAuth();
  const users = useAsync(() => get<List<User>>("users?limit=200").then((r) => r.data));
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ email: "", display_name: "", role: "operator", password: "" });
  const [err, setErr] = useState<unknown>();
  const create = async () => {
    try { await post("users", f); setOpen(false); setF({ email: "", display_name: "", role: "operator", password: "" }); users.reload(); } catch (e) { setErr(e); }
  };
  return (
    <div>
      <PageHeader title="Users" sub="People who can sign in to this dashboard." actions={<button className="btn btn-primary" onClick={() => setOpen(true)}><Plus size={14} /> User</button>} />
      <ErrorNote error={users.error} />
      {users.data?.length ? (
        <table className="table">
          <thead><tr><th>Name</th><th>Email</th><th>Role</th><th>Last sign-in</th><th /></tr></thead>
          <tbody>
            {users.data.map((u) => (
              <tr key={u.id}>
                <td className="font-medium">{u.display_name || "—"}{u.id === me?.id && <span className="text-ink-3 font-normal"> (you)</span>}</td>
                <td className="text-ink-2">{u.email}</td>
                <td>{u.role === "owner" || u.id === me?.id ? <Badge tone="accent">{u.role}</Badge> : (
                  <select className="input h-7 w-32" value={u.role} onChange={async (e) => { await patch(`users/${u.id}`, { role: e.target.value }).catch(toastError); users.reload(); }}>
                    {["admin", "operator", "viewer"].map((r) => <option key={r}>{r}</option>)}</select>)}</td>
                <td className="text-ink-2">{ago(u.last_login_at)}</td>
                <td className="text-right">{u.role !== "owner" && u.id !== me?.id && (
                  <button className="btn btn-sm" onClick={async () => { await patch(`users/${u.id}`, { disabled: !u.disabled }).catch(toastError); users.reload(); }}>{u.disabled ? "Enable" : "Disable"}</button>)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      ) : <Empty icon={<UsersIcon size={28} />} title="No users" />}
      {open && (
        <Modal title="New user" onClose={() => setOpen(false)}
          footer={<><button className="btn" onClick={() => setOpen(false)}>Cancel</button><button className="btn btn-primary" onClick={create}>Create</button></>}>
          <Field label="Email"><input className="input" type="email" autoFocus value={f.email} onChange={(e) => setF({ ...f, email: e.target.value })} /></Field>
          <Field label="Name"><input className="input" value={f.display_name} onChange={(e) => setF({ ...f, display_name: e.target.value })} /></Field>
          <Field label="Role" hint={roleHint[f.role]}><select className="input" value={f.role} onChange={(e) => setF({ ...f, role: e.target.value })}>{["admin", "operator", "viewer"].map((r) => <option key={r}>{r}</option>)}</select></Field>
          <Field label="Initial password" hint="At least 12 characters. Share it securely; they can change it after signing in.">
            <input className="input" type="password" autoComplete="new-password" value={f.password} onChange={(e) => setF({ ...f, password: e.target.value })} /></Field>
          <ErrorNote error={err} />
        </Modal>
      )}
    </div>
  );
}
