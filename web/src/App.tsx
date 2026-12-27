import { lazy, Suspense } from "react";
import { BrowserRouter, Navigate, Route, Routes } from "react-router-dom";
import { AuthProvider, useAuth } from "./lib/auth";
import { Layout } from "./components/Layout";
import { Toasts } from "./components/ui";
import Login from "./pages/Login";
import Matrix from "./pages/Matrix";
import Media from "./pages/Media";
import Library from "./pages/Library";
import Alerts from "./pages/Alerts";
import Profiles from "./pages/Profiles";
import Embeds from "./pages/Embeds";
import Keys from "./pages/Keys";
import Storage from "./pages/Storage";
import Users from "./pages/Users";
import System from "./pages/System";

// The clip desk is public (its link is the key) and loads on its own, without the dashboard.
const Desk = lazy(() => import("./pages/Desk"));

function Gate() {
  const { user, ready } = useAuth();
  if (!ready) return <div className="h-full grid place-items-center text-ink-3">Loading…</div>;
  if (!user) return <Login />;
  return (
    <Routes>
      <Route element={<Layout />}>
        <Route index element={<Matrix />} />
        <Route path="media" element={<Media />} />
        <Route path="library" element={<Library />} />
        <Route path="alerts" element={<Alerts />} />
        <Route path="profiles" element={<Profiles />} />
        <Route path="players" element={<Embeds />} />
        <Route path="keys" element={<Keys />} />
        <Route path="storage" element={<Storage />} />
        <Route path="users" element={<Users />} />
        <Route path="system" element={<System />} />
        <Route path="*" element={<Navigate to="/" replace />} />
      </Route>
    </Routes>
  );
}

export default function App() {
  return (
    <AuthProvider>
      <BrowserRouter>
        <Routes>
          <Route path="/desk/:key" element={<Suspense fallback={null}><Desk /></Suspense>} />
          <Route path="*" element={<Gate />} />
        </Routes>
        <Toasts />
      </BrowserRouter>
    </AuthProvider>
  );
}
