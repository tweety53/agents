// App is the shell every view mounts inside: a minimal hash router, with no
// router dependency. The live state board is the default route: an empty or
// unrecognised hash resolves to it.
import { useEffect, useState, type ReactElement } from "react";
import { VIEW_NAMES, type ViewName } from "./api";
import { AgentRoles } from "./views/AgentRoles";
import { FlowHealth } from "./views/FlowHealth";
import { RunDetail } from "./views/RunDetail";
import { Reviewers } from "./views/Reviewers";
import { SelfReview } from "./views/SelfReview";
import { SpendOverTime } from "./views/SpendOverTime";
import { SpendByStage } from "./views/SpendByStage";
import { StateBoard } from "./views/StateBoard";

const DEFAULT_VIEW: ViewName = "state-board";

const VIEW_LABELS: Record<ViewName, string> = {
  "state-board": "Live state board",
  spend: "Spend over time",
  "spend-stages": "Spend by stage",
  reviewers: "Reviewers",
  "flow-health": "Flow guards",
  "self-review": "Self-review",
  "agent-roles": "Agent roles",
};

const VIEW_COMPONENTS: Record<ViewName, () => ReactElement> = {
  "state-board": StateBoard,
  spend: SpendOverTime,
  "spend-stages": SpendByStage,
  reviewers: Reviewers,
  "flow-health": FlowHealth,
  "self-review": SelfReview,
  "agent-roles": AgentRoles,
};

function isViewName(v: string): v is ViewName {
  return (VIEW_NAMES as readonly string[]).includes(v);
}

/**
 * The current route: a static statistics view, or the run-detail route a
 * state-board row links into, whose URL carries data (project, change) no
 * view slug does.
 */
type Route =
  | { kind: "view"; view: ViewName }
  | { kind: "run"; project: string; change: string };

/**
 * Matches "run/<project>/<change>" against the hash without its leading "#/".
 * Both segments are percent-decoded, as StateBoard's link encodes each one, so a
 * "/", "#" or "?" in a name is not taken for a separator.
 */
function parseRunRoute(hash: string): { project: string; change: string } | null {
  const match = /^run\/([^/]+)\/([^/]+)$/.exec(hash);
  if (!match) return null;
  return { project: decodeURIComponent(match[1]), change: decodeURIComponent(match[2]) };
}

// The hash is split into path and query before either matcher sees it: a
// `?from=…&to=…` left on it would defeat the view-name match and be absorbed
// into the change segment.
function splitHash(hash: string): { path: string; query: string } {
  const qIndex = hash.indexOf("?");
  return qIndex === -1 ? { path: hash, query: "" } : { path: hash.slice(0, qIndex), query: hash.slice(qIndex + 1) };
}

function currentRoute(): Route {
  const hash = window.location.hash.replace(/^#\/?/, "");
  const { path } = splitHash(hash);
  const run = parseRunRoute(path);
  if (run) {
    return { kind: "run", ...run };
  }
  return { kind: "view", view: isViewName(path) ? path : DEFAULT_VIEW };
}

function useHashRoute(): Route {
  const [route, setRoute] = useState<Route>(currentRoute());
  useEffect(() => {
    const onHashChange = () => setRoute(currentRoute());
    window.addEventListener("hashchange", onHashChange);
    return () => window.removeEventListener("hashchange", onHashChange);
  }, []);
  return route;
}

export function App() {
  const route = useHashRoute();

  const ActiveView = route.kind === "view" ? VIEW_COMPONENTS[route.view] : null;

  return (
    <div className="app-shell">
      <header>
        <h1>flow stats</h1>
        <nav aria-label="Statistics views">
          <ul>
            {VIEW_NAMES.map((v) => (
              <li key={v}>
                <a href={`#/${v}`} aria-current={route.kind === "view" && route.view === v ? "page" : undefined}>
                  {VIEW_LABELS[v]}
                </a>
              </li>
            ))}
          </ul>
        </nav>
      </header>
      <main>
        {route.kind === "run" ? (
          <RunDetail project={route.project} change={route.change} />
        ) : (
          ActiveView && (
            <ActiveView />
          )
        )}
      </main>
    </div>
  );
}
