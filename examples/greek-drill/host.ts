import { Platform } from "react-native";
import { useEffect, useState } from "react";
type Host = {
  initData: string;
  colorScheme: string;
  viewportStableHeight: number;
  contentSafeAreaInset?: Insets;
  safeAreaInset?: Insets;
  BackButton: {
    show(): void;
    hide(): void;
    onClick(fn: () => void): void;
    offClick(fn: () => void): void;
  };
  ready(): void;
  close(): void;
  onEvent(name: string, fn: () => void): void;
  offEvent(name: string, fn: () => void): void;
};
type Insets = { left: number; right: number; top: number; bottom: number };
const web = Platform.OS === "web" && typeof window !== "undefined";
const host = web
  ? (window as Window & { Telegram?: { WebApp: Host } }).Telegram?.WebApp
  : undefined;
// Keep only a non-secret host marker through Expo Router redirects and reloads.
function readLaunch() {
  if (!web) return { mode: "mobile" as const, raw: "" };
  const url = new URL(window.location.href);
  const fragment = new URLSearchParams(url.hash.slice(1));
  const marked = (params: URLSearchParams) =>
    Array.from(params.keys()).some((key) => key.startsWith("tgWebApp"));
  if (
    !host &&
    !marked(fragment) &&
    !marked(url.searchParams) &&
    !url.searchParams.getAll("host").includes("telegram")
  )
    return { mode: "browser" as const, raw: "" };
  const data = fragment.getAll("tgWebAppData");
  window.history.replaceState(
    window.history.state,
    "",
    url.pathname + "?host=telegram",
  );
  return {
    mode: "telegram" as const,
    raw: host?.initData ?? (data.length === 1 ? data[0] : ""),
  };
}
export const login = readLaunch();
export const origin = web
  ? window.location.origin
  : (process.env.EXPO_PUBLIC_API_URL ?? "http://127.0.0.1:4173");
export function useHost() {
  const [, refresh] = useState(0);
  useEffect(() => {
    if (!host) return;
    const update = () => refresh((n) => n + 1),
      back = () => host.close();
    const events = [
      "themeChanged",
      "viewportChanged",
      "safeAreaChanged",
      "contentSafeAreaChanged",
    ];
    events.forEach((e) => host.onEvent(e, update));
    host.BackButton.onClick(back);
    host.BackButton.show();
    host.ready();
    return () => {
      events.forEach((e) => host.offEvent(e, update));
      host.BackButton.offClick(back);
      host.BackButton.hide();
    };
  }, []);
  const pad = (side: keyof Insets) =>
    (host?.safeAreaInset?.[side] ?? 0) +
    (host?.contentSafeAreaInset?.[side] ?? 0);
  return {
    scheme: host?.colorScheme,
    style: {
      maxHeight: host?.viewportStableHeight || undefined,
      paddingTop: pad("top"),
      paddingBottom: pad("bottom"),
      paddingLeft: pad("left"),
      paddingRight: pad("right"),
    },
  };
}
