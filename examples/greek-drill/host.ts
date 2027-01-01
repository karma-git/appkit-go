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
const launch = new URLSearchParams(web ? window.location.hash.slice(1) : "");
export const login =
  host || launch.has("tgWebAppData")
    ? {
        mode: "telegram" as const,
        raw: host?.initData ?? launch.get("tgWebAppData") ?? "",
      }
    : { mode: web ? ("browser" as const) : ("mobile" as const), raw: "" };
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
