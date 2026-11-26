// The installable admin (specs-v2/44): service worker registration with an
// update prompt, the install prompt, and Web Push on this device.
import { api, storePath } from "./api";

let waiting: ServiceWorker | null = null;
const listeners = new Set<() => void>();

// registerServiceWorker: production only (dev and tests run without one).
export function registerServiceWorker() {
  if (!import.meta.env.PROD || !("serviceWorker" in navigator)) return;
  window.addEventListener("load", () => {
    navigator.serviceWorker.register("/sw.js").then((reg) => {
      const track = (w: ServiceWorker | null) => {
        if (!w) return;
        w.addEventListener("statechange", () => {
          // A new version installed while an old one runs this page.
          if (w.state === "installed" && navigator.serviceWorker.controller) {
            waiting = w;
            listeners.forEach((l) => l());
          }
        });
      };
      if (reg.waiting && navigator.serviceWorker.controller) { waiting = reg.waiting; listeners.forEach((l) => l()); }
      reg.addEventListener("updatefound", () => track(reg.installing));
      setInterval(() => void reg.update().catch(() => undefined), 60 * 60 * 1000);
    }).catch(() => undefined);
    let reloading = false;
    navigator.serviceWorker.addEventListener("controllerchange", () => {
      if (!reloading) { reloading = true; location.reload(); }
    });
  });
}

export const updateWaiting = () => !!waiting;
export function onUpdate(fn: () => void) { listeners.add(fn); return () => { listeners.delete(fn); }; }
export function applyUpdate() { waiting?.postMessage("skip-waiting"); }

// ---------- install ----------

type InstallEvent = Event & { prompt: () => Promise<void>; userChoice: Promise<{ outcome: string }> };
let installEvent: InstallEvent | null = null;
const installListeners = new Set<() => void>();
if (typeof window !== "undefined") {
  window.addEventListener("beforeinstallprompt", (e) => {
    e.preventDefault();
    installEvent = e as InstallEvent;
    installListeners.forEach((l) => l());
  });
  window.addEventListener("appinstalled", () => { installEvent = null; installListeners.forEach((l) => l()); });
}
export const canPromptInstall = () => !!installEvent;
export function onInstallable(fn: () => void) { installListeners.add(fn); return () => { installListeners.delete(fn); }; }
export async function promptInstall() {
  if (!installEvent) return false;
  await installEvent.prompt();
  const { outcome } = await installEvent.userChoice;
  installEvent = null;
  return outcome === "accepted";
}
export const isStandalone = () =>
  window.matchMedia?.("(display-mode: standalone)").matches || (navigator as Navigator & { standalone?: boolean }).standalone === true;
// isHandheld: a phone or tablet (a touch screen with no mouse), where
// installing the admin and phone notifications make sense. Desktops,
// including ones with touch screens, report a mouse that can hover.
export const isHandheld = () =>
  typeof window !== "undefined" && !!window.matchMedia?.("(hover: none) and (pointer: coarse)").matches;
export const isIOS = () => /iphone|ipad|ipod/i.test(navigator.userAgent) && !/crios|fxios/i.test(navigator.userAgent);

// ---------- push ----------

export type PushConfig = { web_push_key: string; web_push: boolean; types: { type: string; default: boolean }[] };

export const pushSupported = () => "serviceWorker" in navigator && "PushManager" in window && "Notification" in window;

const b64ToBytes = (b64: string) => {
  const s = atob(b64.replace(/-/g, "+").replace(/_/g, "/") + "=".repeat((4 - (b64.length % 4)) % 4));
  return Uint8Array.from(s, (c) => c.charCodeAt(0));
};

export async function currentSubscription() {
  if (!pushSupported()) return null;
  const reg = await navigator.serviceWorker.getRegistration();
  return (await reg?.pushManager.getSubscription()) ?? null;
}

// enablePush asks permission, subscribes this browser and registers it in the store.
export async function enablePush(storeId: string, key: string) {
  if ((await Notification.requestPermission()) !== "granted") throw new Error("denied");
  const reg = await navigator.serviceWorker.ready;
  const sub = (await reg.pushManager.getSubscription())
    ?? await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: b64ToBytes(key) });
  const json = sub.toJSON() as { endpoint: string; keys: { p256dh: string; auth: string } };
  await api(storePath(storeId, "/push/devices"), { body: { provider: "webpush", platform: "web", endpoint: json.endpoint, keys: json.keys,
    device_name: deviceName() } });
}

export async function disablePush(storeId: string) {
  const sub = await currentSubscription();
  if (!sub) return;
  await api(storePath(storeId, "/push/devices/remove"), { body: { endpoint: sub.endpoint } }).catch(() => undefined);
  await sub.unsubscribe().catch(() => undefined);
}

function deviceName() {
  const ua = navigator.userAgent;
  const os = /android/i.test(ua) ? "Android" : /iphone|ipad/i.test(ua) ? "iPhone" : /mac os/i.test(ua) ? "Mac" : /windows/i.test(ua) ? "Windows" : "";
  const br = /edg\//i.test(ua) ? "Edge" : /chrome|crios/i.test(ua) ? "Chrome" : /firefox|fxios/i.test(ua) ? "Firefox" : /safari/i.test(ua) ? "Safari" : "Browser";
  return os ? `${br} on ${os}` : br;
}
