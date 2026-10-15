// format runs Prettier in a lazily started worker.
let worker: Worker | null = null;
let seq = 0;
const pending = new Map<number, { resolve: (s: string) => void; reject: (e: Error) => void }>();

export const canFormat = (path: string) => /\.(css|js|json)$/.test(path);

export function format(path: string, code: string): Promise<string> {
  if (!worker) {
    worker = new Worker(new URL("./format.worker.ts", import.meta.url), { type: "module" });
    worker.onmessage = (e: MessageEvent<{ id: number; code?: string; error?: string }>) => {
      const p = pending.get(e.data.id);
      pending.delete(e.data.id);
      if (!p) return;
      if (e.data.error !== undefined) p.reject(new Error(e.data.error));
      else p.resolve(e.data.code ?? "");
    };
  }
  const id = ++seq;
  return new Promise((resolve, reject) => {
    pending.set(id, { resolve, reject });
    worker!.postMessage({ id, path, code });
  });
}
