import { createContext, useCallback, useContext, useEffect, useMemo, useState } from "react";
import type { ReactNode } from "react";

/**
 * A ~80-line router, on purpose: the dashboard needs path matching and nothing
 * else, and a routing dependency in a bundle that ships inside a Go binary is
 * weight with no return.
 *
 * EVERY route lives under `/ui/…`. That is not a style choice: `internal/web`'s
 * SPA fallback reserves `/api`, `/metrics`, `/healthz`, `/enroll`, `/heartbeat`,
 * `/runs`, `/fleet`, `/x`, `/llm`, `/mcp`, `/a2a` and `/.well-known` in EVERY
 * mode and 404s them as API paths. A client-side route named `/runs` or `/fleet`
 * would therefore never reach this app — the hub owns those at the root. The
 * prefix is asserted against `/api/capabilities`'s `reserved_prefixes` at
 * runtime, so this comment cannot go quietly stale.
 */
export const UI_PREFIX = "/ui";

export interface RouteMatch {
  /** The path within the UI namespace, e.g. "/agents/helper". */
  path: string;
  /** Positional segments captured by a pattern's `:name` parts. */
  params: Record<string, string>;
  /** The query string of the current location. */
  query: URLSearchParams;
}

interface RouterValue extends RouteMatch {
  navigate(to: string, opts?: { replace?: boolean }): void;
}

const RouterContext = createContext<RouterValue | undefined>(undefined);

function currentPath(): string {
  const { pathname, search } = window.location;
  const inside = pathname.startsWith(UI_PREFIX) ? pathname.slice(UI_PREFIX.length) : pathname;
  return (inside === "" ? "/" : inside) + search;
}

export function Router({ children }: { children: ReactNode }): JSX.Element {
  const [loc, setLoc] = useState(currentPath);

  useEffect(() => {
    const onPop = (): void => setLoc(currentPath());
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const navigate = useCallback((to: string, opts?: { replace?: boolean }) => {
    const url = UI_PREFIX + (to.startsWith("/") ? to : "/" + to);
    if (opts?.replace) window.history.replaceState(null, "", url);
    else window.history.pushState(null, "", url);
    setLoc(to);
    window.scrollTo(0, 0);
  }, []);

  const value = useMemo<RouterValue>(() => {
    const [path, search = ""] = loc.split("?");
    return { path: path || "/", params: {}, query: new URLSearchParams(search), navigate };
  }, [loc, navigate]);

  // A bare `/` (or any non-/ui path the SPA fallback served) lands on the agents
  // list, so a bookmark of the root works.
  useEffect(() => {
    if (!window.location.pathname.startsWith(UI_PREFIX)) navigate(value.path === "/" ? "/agents" : value.path, { replace: true });
    else if (value.path === "/") navigate("/agents", { replace: true });
  }, [value.path, navigate]);

  return <RouterContext.Provider value={value}>{children}</RouterContext.Provider>;
}

export function useRouter(): RouterValue {
  const ctx = useContext(RouterContext);
  if (!ctx) throw new Error("useRouter outside a Router");
  return ctx;
}

/**
 * match tests a pattern like "/agents/:name" against a path, returning the
 * captured params or undefined.
 */
export function match(pattern: string, path: string): Record<string, string> | undefined {
  const pp = pattern.split("/").filter(Boolean);
  const cp = path.split("/").filter(Boolean);
  if (pp.length !== cp.length) return undefined;
  const params: Record<string, string> = {};
  for (let i = 0; i < pp.length; i++) {
    const p = pp[i]!;
    const c = cp[i]!;
    if (p.startsWith(":")) params[p.slice(1)] = decodeURIComponent(c);
    else if (p !== c) return undefined;
  }
  return params;
}

/** An in-app link. Plain <a> semantics (middle-click, copy) with no full reload. */
export function Link({
  to,
  children,
  className,
  title,
}: {
  to: string;
  children: ReactNode;
  className?: string;
  title?: string;
}): JSX.Element {
  const { navigate } = useRouter();
  return (
    <a
      href={UI_PREFIX + to}
      className={className}
      title={title}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
        e.preventDefault();
        navigate(to);
      }}
    >
      {children}
    </a>
  );
}
