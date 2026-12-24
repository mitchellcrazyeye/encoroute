import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from "react";
import { onSessionEnd, post, refreshSession, setToken } from "../api/client";
import type { Session, User } from "../api/types";

type Auth = {
  user: User | null;
  scopes: Set<string>;
  ready: boolean;
  login: (email: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
  can: (scope: string) => boolean;
};

const Ctx = createContext<Auth>(null!);
export const useAuth = () => useContext(Ctx);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [sess, setSess] = useState<Session | null>(null);
  const [ready, setReady] = useState(false);

  const adopt = useCallback((s: Session | null) => {
    setToken(s?.access_token ?? null);
    setSess(s);
  }, []);

  useEffect(() => {
    onSessionEnd(() => adopt(null));
    refreshSession().then((s) => { adopt(s); setReady(true); });
  }, [adopt]);

  // Renew the 15-minute access token a minute before it expires.
  useEffect(() => {
    if (!sess) return;
    const t = setTimeout(() => refreshSession().then(adopt), Math.max(30, sess.expires_in - 60) * 1000);
    return () => clearTimeout(t);
  }, [sess, adopt]);

  const login = async (email: string, password: string) => {
    const s = await post<Session>("auth/login", { email, password });
    adopt(s);
  };
  const logout = async () => {
    await post("auth/logout").catch(() => {});
    adopt(null);
  };
  const scopes = new Set(sess?.scopes ?? []);
  return (
    <Ctx.Provider value={{ user: sess?.user ?? null, scopes, ready, login, logout, can: (s) => scopes.has(s) }}>
      {children}
    </Ctx.Provider>
  );
}
