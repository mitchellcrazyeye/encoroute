import { createContext, useContext, useEffect } from "react";
import { get } from "../../api/client";
import type { Input, List, Output, Profile, Route, Slate, StorageTarget, Timelapse } from "../../api/types";
import { live } from "../../lib/live";
import { usePoll } from "../ui";

export type Graph = {
  inputs: Input[]; routes: Route[]; outputs: Output[]; profiles: Profile[]; slates: Slate[]; storage: StorageTarget[]; timelapses: Timelapse[];
};

async function load(): Promise<Graph> {
  const opt = <T,>(p: Promise<List<T>>) => p.then((r) => r.data).catch(() => [] as T[]);
  const [inputs, routes, outputs, profiles, slates, storage, timelapses] = await Promise.all([
    get<List<Input>>("inputs?limit=500").then((r) => r.data),
    get<List<Route>>("routes?limit=500").then((r) => r.data),
    get<List<Output>>("outputs?limit=500").then((r) => r.data),
    opt(get<List<Profile>>("profiles")),
    opt(get<List<Slate>>("slates")),
    opt(get<List<StorageTarget>>("storage-targets")),
    opt(get<List<Timelapse>>("timelapses")),
  ]);
  return { inputs, routes, outputs, profiles, slates, storage, timelapses };
}

export function useGraph() {
  const g = usePoll(load, 4000);
  useEffect(() => {
    if (g.data) live.watch(g.data.inputs.map((i) => i.id));
  }, [g.data]);
  return g;
}

export const GraphCtx = createContext<{ graph: Graph; reload: () => void }>(null!);
export const useGraphCtx = () => useContext(GraphCtx);
