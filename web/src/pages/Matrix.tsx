import { useCallback, useEffect, useMemo, useState } from "react";
import { Background, BackgroundVariant, Controls, MiniMap, ReactFlow, ReactFlowProvider, useReactFlow,
  type Edge, type Node, type NodeChange, applyNodeChanges } from "@xyflow/react";
import "@xyflow/react/dist/base.css";
import { LayoutGrid, List, Network, Plus, Waypoints } from "lucide-react";
import { useIsMobile } from "../lib/mobile";
import { MobileList } from "../components/matrix/MobileList";
import { patch } from "../api/client";
import type { Input, Route } from "../api/types";
import { useAuth } from "../lib/auth";
import { useLive } from "../lib/live";
import { Empty, ErrorNote, cx } from "../components/ui";
import { GraphCtx, useGraph, type Graph } from "../components/matrix/data";
import { nodeTypes } from "../components/matrix/nodes";
import { AddInputDialog, AddOutputDialog, AddRouteDialog } from "../components/matrix/dialogs";
import { InputPanel } from "../components/matrix/InputPanel";
import { RoutePanel } from "../components/matrix/RoutePanel";
import { OutputPanel } from "../components/matrix/OutputPanel";
import { TimelapsePanel } from "../components/matrix/TimelapsePanel";

const COL = [0, 360, 720];
const ROW = 150;

/** Auto-places nodes without a saved position: inputs in column 1, their routes and outputs to the right. */
function layout(g: Graph, saved: Map<string, { x: number; y: number }>) {
  const pos = new Map<string, { x: number; y: number }>();
  let y = 0;
  for (const i of g.inputs) {
    const routes = g.routes.filter((r) => r.input_id === i.id);
    const startY = y;
    let ry = y;
    for (const r of routes) {
      const outs: { id: string }[] = [...g.outputs.filter((o) => o.route_id === r.id), ...g.timelapses.filter((t) => t.route_id === r.id)];
      const oy = ry;
      outs.forEach((o, k) => pos.set(o.id, saved.get(o.id) ?? { x: COL[2], y: oy + k * ROW }));
      pos.set(r.id, saved.get(r.id) ?? { x: COL[1], y: ry + Math.max(0, (outs.length - 1) * ROW) / 2 });
      ry += Math.max(1, outs.length) * ROW;
    }
    pos.set(i.id, saved.get(i.id) ?? { x: COL[0], y: startY + Math.max(0, ry - startY - ROW) / 2 });
    y = Math.max(ry, y + ROW) + 30;
  }
  return pos;
}

type Sel = { kind: "input" | "route" | "output" | "timelapse"; id: string } | null;

function Canvas({ graph, reload }: { graph: Graph; reload: () => void }) {
  const { can } = useAuth();
  const lv = useLive();
  const rf = useReactFlow();
  const [sel, setSel] = useState<Sel>(null);
  const [dialog, setDialog] = useState<{ kind: "input" } | { kind: "route"; input: Input } | { kind: "output"; route: Route } | null>(null);
  const [nodes, setNodes] = useState<Node[]>([]);
  const [auto, setAuto] = useState(false);
  const mobile = useIsMobile();
  const [mapOnPhone, setMapOnPhone] = useState(() => localStorage.getItem("matrix.phoneView") === "map");
  const listView = mobile && !mapOnPhone;
  const toggleView = () => { localStorage.setItem("matrix.phoneView", mapOnPhone ? "list" : "map"); setMapOnPhone(!mapOnPhone); };

  const saved = useMemo(() => {
    const m = new Map<string, { x: number; y: number }>();
    if (auto) return m;
    for (const x of [...graph.inputs, ...graph.routes, ...graph.outputs, ...graph.timelapses]) if (x.ui_position && typeof x.ui_position.x === "number") m.set(x.id, x.ui_position);
    return m;
  }, [graph, auto]);

  const liveInput = useCallback((id: string) => !!(lv.stats.get(id)?.live ?? graph.inputs.find((i) => i.id === id)?.status?.live), [lv, graph.inputs]);

  // Rebuild nodes when data changes, keeping positions the user is dragging.
  useEffect(() => {
    const pos = layout(graph, saved);
    setNodes((prev) => {
      const cur = new Map(prev.map((n) => [n.id, n]));
      // Keep React Flow's measured size, or the node is hidden again until it is re-measured.
      const mk = (id: string, type: string, data: Record<string, unknown>): Node => {
        const old = cur.get(id);
        return { ...old, id, type, data, position: old?.dragging ? old.position : pos.get(id)!, selected: sel?.id === id };
      };
      return [
        ...graph.inputs.map((i) => mk(i.id, "input", { input: i, onAdd: () => setDialog({ kind: "route", input: i }) })),
        ...graph.routes.map((r) => mk(r.id, "route", {
          route: r, profile: graph.profiles.find((p) => p.id === r.profile_id), live: liveInput(r.input_id),
          audioFrom: r.audio_input_id ? graph.inputs.find((i) => i.id === r.audio_input_id)?.name : undefined,
          onAdd: () => setDialog({ kind: "output", route: r }),
        })),
        ...graph.outputs.map((o) => mk(o.id, "output", { output: o })),
        ...graph.timelapses.map((t) => mk(t.id, "timelapse", { timelapse: t })),
      ];
    });
  }, [graph, saved, sel, liveInput]);

  const edges: Edge[] = useMemo(() => [
    ...graph.routes.map((r) => ({
      id: `e-${r.input_id}-${r.id}`, source: r.input_id, target: r.id, animated: liveInput(r.input_id) && r.enabled,
      className: liveInput(r.input_id) ? "live" : "",
    })),
    ...graph.routes.filter((r) => r.audio_input_id && graph.inputs.some((i) => i.id === r.audio_input_id)).map((r) => ({
      id: `a-${r.audio_input_id}-${r.id}`, source: r.audio_input_id!, target: r.id,
      animated: liveInput(r.audio_input_id!) && r.enabled, className: `audio ${liveInput(r.audio_input_id!) ? "live" : ""}`,
    })),
    ...graph.outputs.map((o) => {
      const r = graph.routes.find((x) => x.id === o.route_id);
      const on = o.status?.state === "live" || (o.mode === "pull" && (o.status?.viewers ?? 0) > 0);
      return { id: `e-${o.route_id}-${o.id}`, source: o.route_id, target: o.id, animated: on,
        className: r?.mode === "transcode" && on ? "encode" : on ? "live" : "" };
    }),
    ...graph.timelapses.map((t) => {
      const on = t.enabled && t.status.state === "capturing";
      return { id: `e-${t.route_id}-${t.id}`, source: t.route_id, target: t.id, animated: false, className: on ? "live" : "" };
    }),
  ], [graph, liveInput]);

  const onNodesChange = useCallback((ch: NodeChange[]) => setNodes((n) => applyNodeChanges(ch, n)), []);
  const onDragStop = useCallback(async (_: unknown, node: Node) => {
    const kind = node.type === "input" ? "inputs" : node.type === "route" ? "routes" : node.type === "timelapse" ? "timelapses" : "outputs";
    const p = { x: Math.round(node.position.x), y: Math.round(node.position.y) };
    setAuto(false);
    await patch(`${kind}/${node.id}`, { ui_position: p }).catch(() => {});
    reload();
  }, [reload]);

  const arrange = async () => {
    setAuto(true);
    const pos = layout(graph, new Map());
    await Promise.all([
      ...graph.inputs.map((i) => patch(`inputs/${i.id}`, { ui_position: pos.get(i.id) })),
      ...graph.routes.map((r) => patch(`routes/${r.id}`, { ui_position: pos.get(r.id) })),
      ...graph.outputs.map((o) => patch(`outputs/${o.id}`, { ui_position: pos.get(o.id) })),
      ...graph.timelapses.map((t) => patch(`timelapses/${t.id}`, { ui_position: pos.get(t.id) })),
    ]).catch(() => {});
    reload();
    setTimeout(() => rf.fitView({ padding: 0.15, duration: 300 }), 100);
  };

  const selInput = sel?.kind === "input" ? graph.inputs.find((i) => i.id === sel.id) : undefined;
  const selRoute = sel?.kind === "route" ? graph.routes.find((r) => r.id === sel.id) : undefined;
  const selOutput = sel?.kind === "output" ? graph.outputs.find((o) => o.id === sel.id) : undefined;
  const selTimelapse = sel?.kind === "timelapse" ? graph.timelapses.find((t) => t.id === sel.id) : undefined;
  const liveCount = graph.inputs.filter((i) => liveInput(i.id)).length;
  const pushLive = graph.outputs.filter((o) => o.mode === "push" && o.status?.state === "live").length;
  const pushBad = graph.outputs.filter((o) => o.status?.state === "retrying" || o.status?.state === "error").length;

  return (
    <div className={listView ? "relative min-h-full" : "absolute inset-0"}>
      <div className={cx("z-10 flex items-center gap-2 pointer-events-none",
        listView ? "sticky top-0 px-3 py-2.5 bg-bg/90 backdrop-blur border-b border-line" : "absolute top-3 left-3 right-3 md:left-4 md:right-4")}>
        <div className="card pointer-events-auto flex items-center gap-3 md:gap-4 px-3 h-9 text-xs min-w-0">
          <span className="font-semibold items-center gap-1.5 hidden md:flex"><Network size={14} className="text-accent" /> Signal matrix</span>
          <span className="text-ink-3 whitespace-nowrap"><b className="text-live mono">{liveCount}</b>/{graph.inputs.length} <span className="hidden sm:inline">inputs </span>live</span>
          <span className="text-ink-3 whitespace-nowrap"><b className="text-ink mono">{pushLive}</b> <span className="hidden sm:inline">destinations</span><span className="sm:hidden">out</span> live</span>
          {pushBad > 0 && <span className="text-bad whitespace-nowrap"><b className="mono">{pushBad}</b> failing</span>}
        </div>
        <div className="flex-1" />
        <div className="pointer-events-auto flex gap-2">
          {mobile && <button className="btn px-2.5" onClick={toggleView} title={listView ? "Show the node map" : "Show as a list"}>
            {listView ? <Waypoints size={15} /> : <List size={15} />}</button>}
          {!listView && <button className="btn" onClick={arrange} title="Re-arrange all nodes"><LayoutGrid size={14} /><span className="hidden md:inline"> Arrange</span></button>}
          {can("inputs:write") && <button className="btn btn-primary" onClick={() => setDialog({ kind: "input" })}><Plus size={14} /> Input</button>}
        </div>
      </div>
      {graph.inputs.length === 0 ? (
        <Empty icon={<Network size={32} />} title="No inputs yet"
          action={can("inputs:write") && <button className="btn btn-primary" onClick={() => setDialog({ kind: "input" })}><Plus size={14} /> Add your first input</button>}>
          Add a push or pull input, or a test pattern, then route it to destinations and players.
        </Empty>
      ) : listView ? (
        <MobileList graph={graph} write={can("inputs:write")} onSelect={setSel}
          onAddRoute={(i) => setDialog({ kind: "route", input: i })} onAddOutput={(r) => setDialog({ kind: "output", route: r })} />
      ) : (
        <ReactFlow nodes={nodes} edges={edges} nodeTypes={nodeTypes} onNodesChange={onNodesChange} onNodeDragStop={onDragStop}
          onNodeClick={(_, n) => setSel({ kind: n.type as "input", id: n.id })} onPaneClick={() => setSel(null)}
          nodesConnectable={false} fitView fitViewOptions={{ padding: 0.2, maxZoom: 1 }} minZoom={0.2} maxZoom={1.5}
          proOptions={{ hideAttribution: true }} colorMode="dark">
          <Background variant={BackgroundVariant.Dots} gap={22} size={1} color="#1f2532" />
          <Controls showInteractive={false} position="bottom-left" />
          {!mobile && <MiniMap pannable zoomable position="bottom-right" nodeColor={(n) => (n.type === "input" ? "#38bdf8" : n.type === "route" ? "#a78bfa" : n.type === "timelapse" ? "#fbbf24" : "#34d399")}
            maskColor="#090b10cc" style={{ width: 160, height: 100 }} />}
        </ReactFlow>
      )}
      {selInput && <InputPanel key={selInput.id} input={selInput} onClose={() => setSel(null)} />}
      {selRoute && <RoutePanel key={selRoute.id} route={selRoute} onClose={() => setSel(null)}
        onAddOutput={() => setDialog({ kind: "output", route: selRoute })} onSelectOutput={(id) => setSel({ kind: "output", id })} />}
      {selOutput && <OutputPanel key={selOutput.id} output={selOutput} onClose={() => setSel(null)} />}
      {selTimelapse && <TimelapsePanel key={selTimelapse.id} timelapse={selTimelapse} onClose={() => setSel(null)} />}
      {dialog?.kind === "input" && <AddInputDialog onClose={() => setDialog(null)} onCreated={(i) => { reload(); setSel({ kind: "input", id: i.id }); }} />}
      {dialog?.kind === "route" && <AddRouteDialog input={dialog.input} onClose={() => setDialog(null)} onCreated={(r) => { reload(); setSel({ kind: "route", id: r.id }); }} />}
      {dialog?.kind === "output" && <AddOutputDialog route={dialog.route} onClose={() => setDialog(null)} onCreated={(o) => { reload(); setSel({ kind: "output", id: o.id }); }}
        onCreatedTimelapse={(t) => { reload(); setSel({ kind: "timelapse", id: t.id }); }} />}
    </div>
  );
}

export default function Matrix() {
  const g = useGraph();
  if (!g.data) return g.error ? <div className="p-4 md:p-6"><ErrorNote error={g.error} /></div> : <div className="p-4 md:p-6 text-ink-3">Loading…</div>;
  return (
    <GraphCtx.Provider value={{ graph: g.data, reload: g.reload }}>
      <ReactFlowProvider><Canvas graph={g.data} reload={g.reload} /></ReactFlowProvider>
    </GraphCtx.Provider>
  );
}
