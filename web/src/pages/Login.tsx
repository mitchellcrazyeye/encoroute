import { useEffect, useState } from "react";
import { get, post } from "../api/client";
import { useAuth } from "../lib/auth";
import { ErrorNote, Field } from "../components/ui";

export default function Login() {
  const { login } = useAuth();
  const [setup, setSetup] = useState(false);
  const [f, setF] = useState({ email: "", password: "", display_name: "", setup_token: "" });
  const [err, setErr] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  useEffect(() => { get<{ needs_setup: boolean }>("setup").then((s) => setSetup(s.needs_setup)).catch(() => {}); }, []);
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    setBusy(true);
    setErr(undefined);
    try {
      if (setup) await post("setup", f);
      await login(f.email, f.password);
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  };
  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement>) => setF({ ...f, [k]: e.target.value });
  return (
    <div className="h-full grid place-items-center p-6 bg-[radial-gradient(ellipse_at_top,#0f1b2a,transparent_60%)]">
      <form onSubmit={submit} className="card w-full max-w-sm p-7 space-y-4 shadow-2xl">
        <div className="flex items-center gap-3 mb-2">
          <img src="/favicon.svg" className="h-9 w-9" alt="" />
          <div>
            <div className="font-semibold text-base">Encoroute</div>
            <div className="text-xs text-ink-3">{setup ? "Create the owner account" : "Sign in to the control room"}</div>
          </div>
        </div>
        {setup && (
          <>
            <Field label="Setup token" hint="Printed in the server log on first start.">
              <input className="input mono" value={f.setup_token} onChange={set("setup_token")} required />
            </Field>
            <Field label="Your name"><input className="input" value={f.display_name} onChange={set("display_name")} /></Field>
          </>
        )}
        <Field label="Email"><input className="input" type="email" autoComplete="username" value={f.email} onChange={set("email")} required autoFocus /></Field>
        <Field label="Password" hint={setup ? "At least 12 characters." : undefined}>
          <input className="input" type="password" autoComplete={setup ? "new-password" : "current-password"} value={f.password} onChange={set("password")} required />
        </Field>
        <ErrorNote error={err} />
        <button className="btn btn-primary w-full h-9" disabled={busy}>{busy ? "…" : setup ? "Create account" : "Sign in"}</button>
      </form>
    </div>
  );
}
