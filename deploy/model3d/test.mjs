// Runs the service against a generated textured model:
//   CHROMIUM_PATH=/path/to/chrome npm test
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { test } from "node:test";
import { Document, NodeIO } from "@gltf-transform/core";
import sharp from "sharp";

const PORT = 7199;
const base = `http://127.0.0.1:${PORT}`;

async function model() {
  const doc = new Document();
  const buf = doc.createBuffer();
  // A 40 × 40 grid with a 2560 px photo-like (noisy) texture.
  const n = 40, pos = [], uv = [], idx = [];
  for (let y = 0; y <= n; y++) for (let x = 0; x <= n; x++) {
    pos.push(x / n - 0.5, Math.sin(x / 3) * 0.05, y / n - 0.5);
    uv.push(x / n, y / n);
  }
  for (let y = 0; y < n; y++) for (let x = 0; x < n; x++) {
    const i = y * (n + 1) + x;
    idx.push(i, i + n + 1, i + 1, i + 1, i + n + 1, i + n + 2);
  }
  const png = await sharp({ create: { width: 2560, height: 2560, channels: 3, background: "#c08040", noise: { type: "gaussian", mean: 128, sigma: 20 } } }).png().toBuffer();
  const tex = doc.createTexture("wood").setImage(new Uint8Array(png)).setMimeType("image/png");
  const mat = doc.createMaterial("m").setBaseColorTexture(tex).setRoughnessFactor(0.6);
  const prim = doc.createPrimitive()
    .setAttribute("POSITION", doc.createAccessor().setType("VEC3").setArray(new Float32Array(pos)).setBuffer(buf))
    .setAttribute("TEXCOORD_0", doc.createAccessor().setType("VEC2").setArray(new Float32Array(uv)).setBuffer(buf))
    .setIndices(doc.createAccessor().setType("SCALAR").setArray(new Uint16Array(idx)).setBuffer(buf))
    .setMaterial(mat);
  const mesh = doc.createMesh("grid").addPrimitive(prim);
  doc.createScene().addChild(doc.createNode("grid").setMesh(mesh));
  return Buffer.from(await new NodeIO().writeBinary(doc));
}

async function post(path, body) {
  const r = await fetch(base + path, { method: "POST", body, headers: { "Content-Type": "model/gltf-binary" } });
  return { status: r.status, type: r.headers.get("content-type"), body: Buffer.from(await r.arrayBuffer()) };
}

test("optimize, poster and usdz", { timeout: 180_000 }, async (t) => {
  const srv = spawn(process.execPath, ["server.mjs"], { env: { ...process.env, PORT: String(PORT) }, stdio: "inherit" });
  t.after(() => srv.kill());
  for (let i = 0; i < 50; i++) {
    try { if ((await fetch(base + "/health")).ok) break; } catch {}
    await new Promise((r) => setTimeout(r, 100));
  }
  const glb = await model();

  const opt = await post("/optimize", glb);
  assert.equal(opt.status, 200, opt.body.toString());
  assert.equal(opt.type, "model/gltf-binary");
  assert.ok(opt.body.length < glb.length, `${opt.body.length} < ${glb.length}`);
  const { MeshoptDecoder } = await import("meshoptimizer");
  await MeshoptDecoder.ready;
  const doc = await new NodeIO().registerExtensions((await import("@gltf-transform/extensions")).ALL_EXTENSIONS)
    .registerDependencies({ "meshopt.decoder": MeshoptDecoder })
    .readBinary(new Uint8Array(opt.body));
  const used = doc.getRoot().listExtensionsUsed().map((e) => e.extensionName);
  assert.ok(used.includes("EXT_meshopt_compression"), used.join());
  assert.ok(used.includes("EXT_texture_webp"), used.join());
  const img = doc.getRoot().listTextures()[0];
  const meta = await sharp(Buffer.from(img.getImage())).metadata();
  assert.equal(meta.width, 2048);

  const poster = await post("/poster?size=512", opt.body);
  assert.equal(poster.status, 200, poster.body.toString());
  assert.equal(poster.type, "image/png");
  const p = await sharp(poster.body).stats();
  assert.equal((await sharp(poster.body).metadata()).width, 512);
  assert.ok(!p.isOpaque || p.channels[0].max > 0, "something was drawn");
  const { data } = await sharp(poster.body).raw().toBuffer({ resolveWithObject: true });
  let drawn = 0;
  for (let i = 3; i < data.length; i += 4) if (data[i] > 0) drawn++;
  assert.ok(drawn > 1000, `model pixels: ${drawn}`);

  const usdz = await post("/usdz", opt.body);
  assert.equal(usdz.status, 200, usdz.body.toString());
  assert.equal(usdz.type, "model/vnd.usdz+zip");
  assert.equal(usdz.body.toString("latin1", 0, 4), "PK\x03\x04");
  const nameLen = usdz.body.readUInt16LE(26);
  assert.match(usdz.body.toString("latin1", 30, 30 + nameLen), /\.usd[ac]?$/);

  const bad = await post("/optimize", Buffer.from("not a model"));
  assert.equal(bad.status, 400);
});
