// Sooquna 3D model service (specs-v2/68), called by the worker only (no
// public port):
//   POST /optimize          GLB in, smaller GLB out (optimize.mjs)
//   POST /poster?size=1600  GLB in, PNG out (headless Chromium + three.js)
//   POST /usdz              GLB in, USDZ out (three.js USDZExporter)
//   GET  /health
// One job at a time; the browser restarts every 50 renders. The browser page
// loads only this server's files: every other request is blocked.
import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import puppeteer from "puppeteer-core";
import { optimize } from "./optimize.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const PORT = Number(process.env.PORT || 7100);
const MAX_BYTES = 60 * 1024 * 1024;
const CHROMIUM = process.env.CHROMIUM_PATH || "/usr/bin/chromium";
const origin = `http://127.0.0.1:${PORT}`;

const blobs = new Map(); // token -> GLB, while the page loads it
let browser, page, renders = 0;

async function getPage() {
  if (page && renders < 50) return page;
  if (browser) await browser.close().catch(() => {});
  browser = await puppeteer.launch({
    executablePath: CHROMIUM,
    headless: true,
    // The container is the sandbox (non-root, no outside network needed).
    args: ["--no-sandbox", "--disable-dev-shm-usage", "--use-angle=swiftshader", "--enable-unsafe-swiftshader", "--ignore-gpu-blocklist", "--mute-audio"],
  });
  page = await browser.newPage();
  await page.setRequestInterception(true);
  page.on("request", (r) => (r.url().startsWith(origin + "/") ? r.continue() : r.abort()));
  page.on("pageerror", (e) => console.error("page error:", e.message));
  await page.goto(origin + "/page/index.html", { waitUntil: "load" });
  await page.waitForFunction("window.ready === true", { timeout: 30_000 });
  renders = 0;
  return page;
}

async function inBrowser(fn, glb, ...args) {
  const token = randomUUID();
  blobs.set(token, glb);
  try {
    const p = await getPage();
    renders++;
    const b64 = await p.evaluate((name, t, ...a) => window[name](t, ...a), fn, token, ...args);
    return Buffer.from(b64, "base64");
  } catch (e) {
    page = undefined; // start fresh next time
    throw e;
  } finally {
    blobs.delete(token);
  }
}

// One job at a time: rendering and optimizing are CPU and memory heavy.
let queue = Promise.resolve();
const serial = (fn) => {
  const run = queue.then(fn, fn);
  queue = run.catch(() => {});
  return run;
};

const types = { ".js": "text/javascript", ".mjs": "text/javascript", ".html": "text/html", ".wasm": "application/wasm", ".json": "application/json" };

async function serveFile(res, root, rel) {
  const file = path.resolve(root, rel);
  if (!file.startsWith(root + path.sep)) return notFound(res);
  try {
    const data = await readFile(file);
    res.writeHead(200, { "Content-Type": types[path.extname(file)] || "application/octet-stream" });
    res.end(data);
  } catch {
    notFound(res);
  }
}

function notFound(res) {
  res.writeHead(404, { "Content-Type": "text/plain" });
  res.end("not found");
}

function readBody(req) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let n = 0;
    req.on("data", (c) => {
      n += c.length;
      if (n > MAX_BYTES) {
        reject(Object.assign(new Error("model too large"), { status: 413 }));
        req.destroy();
        return;
      }
      chunks.push(c);
    });
    req.on("end", () => resolve(Buffer.concat(chunks)));
    req.on("error", reject);
  });
}

const threeRoot = path.join(here, "node_modules", "three");
const pageRoot = path.join(here, "page");

const server = http.createServer(async (req, res) => {
  const url = new URL(req.url, origin);
  try {
    if (req.method === "GET") {
      if (url.pathname === "/health") return void res.end("ok");
      if (url.pathname.startsWith("/blob/")) {
        const glb = blobs.get(url.pathname.slice(6));
        if (!glb) return notFound(res);
        res.writeHead(200, { "Content-Type": "model/gltf-binary" });
        return void res.end(glb);
      }
      if (url.pathname.startsWith("/three/")) return serveFile(res, threeRoot, url.pathname.slice(7));
      if (url.pathname.startsWith("/page/")) return serveFile(res, pageRoot, url.pathname.slice(6));
      return notFound(res);
    }
    if (req.method !== "POST") return notFound(res);
    const glb = await readBody(req);
    if (glb.length < 12 || glb.toString("latin1", 0, 4) !== "glTF") {
      res.writeHead(400, { "Content-Type": "text/plain" });
      return void res.end("send a binary glTF (.glb)");
    }
    let out, type;
    switch (url.pathname) {
      case "/optimize":
        out = await serial(() => optimize(glb));
        type = "model/gltf-binary";
        break;
      case "/poster": {
        const size = Math.min(Math.max(Number(url.searchParams.get("size")) || 1600, 256), 2048);
        out = await serial(() => inBrowser("poster", glb, size));
        type = "image/png";
        break;
      }
      case "/usdz":
        out = await serial(() => inBrowser("usdz", glb));
        type = "model/vnd.usdz+zip";
        break;
      default:
        return notFound(res);
    }
    res.writeHead(200, { "Content-Type": type, "Content-Length": out.length });
    res.end(out);
  } catch (e) {
    console.error(req.method, url.pathname, e?.message || e);
    if (!res.headersSent) res.writeHead(e?.status || 500, { "Content-Type": "text/plain" });
    res.end(String(e?.message || "failed").slice(0, 300));
  }
});

server.requestTimeout = 5 * 60_000;
server.listen(PORT, () => console.log(`model3d listening on :${PORT}`));
for (const sig of ["SIGTERM", "SIGINT"]) {
  process.on(sig, async () => {
    server.close();
    await browser?.close().catch(() => {});
    process.exit(0);
  });
}
