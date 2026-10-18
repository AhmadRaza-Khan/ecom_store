// Runs the Admin API reference's code samples (scripts/docs-api.mjs) in every
// language against a local server that records what they send, and checks
// each sends exactly the example's request: method, path, query, token,
// Idempotency-Key, JSON body or file, and saves downloads. Whether those
// requests work is checked against a real store by internal/adminapi
// TestAPIDocsExamples; this checks the code turns into those requests.
//
//   node scripts/check-api-snippets.mjs           a sample of every kind of request
//   node scripts/check-api-snippets.mjs --all     every operation (slow)
//
// Languages whose runtime isn't installed are skipped (and said so).
import { createServer } from "node:http";
import { execFile } from "node:child_process";
import { mkdtemp, mkdir, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { isDeepStrictEqual } from "node:util";
import { apiReference } from "./docs-api.mjs";

const run = promisify(execFile);
const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const all = process.argv.includes("--all");
const TOKEN = "sooquna_at_snippetcheck";

const have = async (cmd, args = ["--version"]) => run(cmd, args).then(() => true, () => false);
const langs = {
  curl: { ok: await have("curl"), file: "s.sh", cmd: (f) => ["bash", [f]] },
  node: { ok: true, file: "s.mjs", cmd: (f) => ["node", [f]] },
  python: { ok: await have("python3", ["-c", "import requests"]), file: "s.py", cmd: (f) => ["python3", [f]] },
  php: { ok: await have("php", ["-r", "exit(function_exists('curl_init') ? 0 : 1);"]), file: "s.php", cmd: (f) => ["php", [f]] },
  go: { ok: await have("go", ["version"]), file: "main.go", cmd: () => ["go", ["run", "."]] },
  csharp: { ok: await have("dotnet"), file: "s.cs", cmd: (f) => ["dotnet", ["run", f]] },
};

// The server: records each request, answers like the API would.
let last = null;
const server = createServer((req, res) => {
  const chunks = [];
  req.on("data", (c) => chunks.push(c));
  req.on("end", () => {
    last = { method: req.method, url: req.url, headers: req.headers, body: Buffer.concat(chunks) };
    if (/\/(pdf|download)(\?|$)/.test(req.url)) {
      res.writeHead(200, { "Content-Type": "application/octet-stream" });
      return res.end("FILE-BYTES");
    }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end('{"ok":true}');
  });
});
await new Promise((r) => server.listen(0, "127.0.0.1", r));
const local = `http://127.0.0.1:${server.address().port}`;

const { requests } = await apiReference(root);
const kinds = (r) => [r.method, r.body !== undefined ? "json" : "", r.idempotent ? "idem" : "", r.file ? "file" : "", r.download ? "dl" : "", r.url.includes("?") ? "query" : ""].join("|");
const sample = all ? requests : [...new Map(requests.map((r) => [kinds(r), r])).values()];

const work = await mkdtemp(join(tmpdir(), "sooquna-snippets-"));
const goDir = join(work, "go");
if (langs.go.ok) {
  await mkdir(goDir, { recursive: true });
  await writeFile(join(goDir, "go.mod"), "module snippetcheck\n\ngo 1.22\n");
  await run("go", ["get", "github.com/google/uuid@v1.6.0"], { cwd: goDir }).catch(() => {});
}

let failures = 0;
let checked = 0;
for (const r of sample) {
  for (const [lang, L] of Object.entries(langs)) {
    if (!L.ok) continue;
    const dir = lang === "go" ? goDir : join(work, `${lang}`);
    await mkdir(dir, { recursive: true });
    if (r.file) await writeFile(join(dir, r.file.name), "UPLOAD-BYTES");
    const code = r.code[lang].replaceAll("https://api.sooquna.com", local);
    const f = join(dir, L.file);
    await writeFile(f, code);
    last = null;
    const [cmd, args] = L.cmd(f);
    const problems = [];
    try {
      await run(cmd, args, { cwd: dir, env: { ...process.env, SOOQUNA_TOKEN: TOKEN }, timeout: 120_000 });
    } catch (e) {
      problems.push(`didn't run: ${(e.stderr || e.message).toString().split("\n").slice(0, 4).join(" ")}`);
    }
    const want = new URL(r.url);
    if (!last) problems.push("sent nothing");
    else {
      const got = new URL(last.url, local);
      if (last.method !== r.method) problems.push(`method ${last.method}`);
      if (got.pathname !== want.pathname) problems.push(`path ${got.pathname}`);
      if (!isDeepStrictEqual(Object.fromEntries(got.searchParams), Object.fromEntries(want.searchParams))) problems.push(`query ${got.search}`);
      if (last.headers["x-sooquna-access-token"] !== TOKEN) problems.push("no token");
      if (r.idempotent !== !!last.headers["idempotency-key"]) problems.push(`Idempotency-Key ${last.headers["idempotency-key"] ?? "missing"}`);
      if (r.file) {
        if (last.body.toString() !== "UPLOAD-BYTES") problems.push("file body");
        if (!String(last.headers["content-type"]).startsWith(r.file.content_type)) problems.push(`content-type ${last.headers["content-type"]}`);
      } else if (r.body !== undefined) {
        let sent;
        try {
          sent = JSON.parse(last.body.toString());
        } catch {
          problems.push("body isn't JSON");
        }
        if (sent !== undefined && !isDeepStrictEqual(sent, r.body)) problems.push(`body ${JSON.stringify(sent).slice(0, 200)}`);
        if (!String(last.headers["content-type"]).startsWith("application/json")) problems.push(`content-type ${last.headers["content-type"]}`);
      } else if (last.body.length) problems.push("unexpected body");
    }
    if (r.download) {
      const saved = await readFile(join(dir, r.download), "utf8").catch(() => null);
      if (saved !== "FILE-BYTES") problems.push("download not saved");
    }
    checked++;
    if (problems.length) {
      failures++;
      console.log(`✗ ${lang} ${r.key}: ${problems.join("; ")}`);
    }
  }
}
server.close();
const skipped = Object.entries(langs).filter(([, L]) => !L.ok).map(([k]) => k);
console.log(`api snippets: ${checked} runs of ${sample.length} requests, ${failures} failed${skipped.length ? `; skipped (not installed): ${skipped.join(", ")}` : ""}`);
process.exit(failures ? 1 : 0);
