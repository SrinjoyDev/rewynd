// The dashboard's routes (Technical Design §5.9): the live list at /, a request's detail at
// /requests/:id and the load view at /load. The core answers each of these paths with the same
// shell, so a deep link or a reload lands on its view. The list fills the shell's toolbar band with
// its listbar, the detail with its crumbs, and the load view with its scope bar.

import { useMemo } from "preact/hooks";
import { LocationProvider, Route, Router, useLocation } from "preact-iso/router";
import type { Meta } from "./api/types.ts";
import { DetailCrumbs, detailMainClass, DetailView } from "./views/Detail/index.tsx";
import { ListBar, RequestsView } from "./views/List.tsx";
import { LoadView } from "./views/Load/index.tsx";
import { LoadScopeBar } from "./views/Load/Scope.tsx";
import { Shell } from "./views/Shell.tsx";

export function App({ meta }: { meta: Meta }) {
  return (
    <LocationProvider>
      <Frame meta={meta} />
    </LocationProvider>
  );
}

function Frame({ meta }: { meta: Meta }) {
  const { path } = useLocation();
  // One component for the list's route, so a re-render never remounts the list.
  const Requests = useMemo(() => () => <RequestsView meta={meta} />, [meta]);
  const Detail = useMemo(() => ({ id }: { id: string }) => <DetailView id={id} meta={meta} />, [meta]);
  const onDetail = path.startsWith("/requests/");
  const toolbar = path === "/" ? <ListBar /> : path === "/load" ? <LoadScopeBar /> : onDetail ? <DetailCrumbs meta={meta} /> : null;
  return (
    <Shell meta={meta} toolbar={toolbar} mainClass={onDetail ? detailMainClass() : undefined}>
      <Router>
        <Route path="/" component={Requests} />
        <Route path="/requests/:id" component={Detail} />
        <Route path="/load" component={LoadView} />
        <Route default component={NotFoundView} />
      </Router>
    </Shell>
  );
}

function Placeholder({ title, note }: { title: string; note: string }) {
  return (
    <section class="placeholder" aria-labelledby="view-title" data-testid="view">
      <h1 id="view-title">{title}</h1>
      <p>{note}</p>
    </section>
  );
}

function NotFoundView() {
  return <Placeholder title="Not found" note="The dashboard has no page at this address." />;
}
