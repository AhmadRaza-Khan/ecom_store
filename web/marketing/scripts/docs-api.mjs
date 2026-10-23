// The Admin API reference of sooquna.com/docs (specs 30, 33): one page per
// resource, each operation with code in cURL, Node, Python, PHP, Go and C#,
// and the response a real store sent (api/examples/testdata, recorded by
// internal/adminapi TestAPIDocsExamples). Sources:
//   api/public-admin-<version>.json        the operations and their scopes
//   api/examples/admin-<version>.yaml      summaries, parameters, bodies
import { readFile, readdir } from "node:fs/promises";
import { join } from "node:path";
import { createHash } from "node:crypto";
import * as yaml from "js-yaml"; // the ES build has named exports only

const BASE = "https://api.sooquna.com/admin/api";

// ---------- values ----------

const sampleID = (seed) => {
  const h = createHash("sha256").update(seed).digest("hex");
  return `0193a1b2-${h.slice(0, 4)}-7${h.slice(4, 7)}-8${h.slice(7, 10)}-${h.slice(10, 22)}`;
};

function lookup(v, path) {
  for (const k of path.split(".").filter(Boolean)) {
    if (v == null) return undefined;
    v = Array.isArray(v) ? v[Number(k)] : v[k];
  }
  return v;
}

// Resolves "$name.path" references the way the test does, against the
// recorded (normalized) responses, so a request's IDs match the responses
// shown above it. References the recording can't answer (lists are cut to
// two items) get a stable sample ID.
function resolver(examples, responses) {
  const saved = {};
  for (const ex of examples) {
    const out = responses[ex.key]?.body;
    if (!out) continue;
    if (typeof ex.save === "string") saved[ex.save] ??= out;
    else if (ex.save) for (const [n, p] of Object.entries(ex.save)) saved[n] ??= lookup(out, String(p));
  }
  const resolve = (v) => {
    if (typeof v === "string") {
      const m = /^\$([a-z_]+)((?:\.[a-z_0-9]+)*)$/.exec(v);
      if (!m) return v;
      const r = lookup(saved[m[1]], m[2]);
      if (r !== undefined && r !== null) return r;
      return m[2].endsWith(".version") ? 1 : sampleID(v);
    }
    if (Array.isArray(v)) return v.map(resolve);
    if (v && typeof v === "object") return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, resolve(x)]));
    return v;
  };
  return resolve;
}

// ---------- code ----------

// Pretty JSON that keeps short arrays and objects on one line, as people write it.
function jsonFlat(v) {
  if (v === null || typeof v !== "object") return JSON.stringify(v);
  if (Array.isArray(v)) return `[${v.map(jsonFlat).join(", ")}]`;
  return `{${Object.entries(v).map(([k, x]) => `${JSON.stringify(k)}: ${jsonFlat(x)}`).join(", ")}}`;
}
function json(v, ind = "") {
  const flat = jsonFlat(v);
  if (v === null || typeof v !== "object" || flat.length + ind.length <= 72) return flat;
  const n = ind + "  ";
  if (Array.isArray(v)) return `[\n${v.map((x) => n + json(x, n)).join(",\n")}\n${ind}]`;
  return `{\n${Object.entries(v).map(([k, x]) => `${n}${JSON.stringify(k)}: ${json(x, n)}`).join(",\n")}\n${ind}}`;
}
const indentLines = (s, pad) => s.split("\n").map((l, i) => (i === 0 ? l : pad + l)).join("\n");

function py(v, ind = "") {
  if (v && typeof v === "object") {
    const one = pyFlat(v);
    if (one.length + ind.length <= 72) return one;
  }
  if (v === null) return "None";
  if (v === true) return "True";
  if (v === false) return "False";
  if (typeof v === "number") return String(v);
  if (typeof v === "string") return JSON.stringify(v);
  const n = ind + "    ";
  if (Array.isArray(v)) return v.length ? `[\n${v.map((x) => n + py(x, n)).join(",\n")},\n${ind}]` : "[]";
  const e = Object.entries(v);
  return e.length ? `{\n${e.map(([k, x]) => `${n}${JSON.stringify(k)}: ${py(x, n)}`).join(",\n")},\n${ind}}` : "{}";
}

function pyFlat(v) {
  if (v === null) return "None";
  if (typeof v === "boolean") return v ? "True" : "False";
  if (typeof v !== "object") return JSON.stringify(v);
  if (Array.isArray(v)) return `[${v.map(pyFlat).join(", ")}]`;
  return `{${Object.entries(v).map(([k, x]) => `${JSON.stringify(k)}: ${pyFlat(x)}`).join(", ")}}`;
}

function phpFlat(v) {
  const q = (s) => `'${String(s).replace(/\\/g, "\\\\").replace(/'/g, "\\'")}'`;
  if (v === null) return "null";
  if (typeof v === "boolean" || typeof v === "number") return String(v);
  if (typeof v === "string") return q(v);
  if (Array.isArray(v)) return `[${v.map(phpFlat).join(", ")}]`;
  const e = Object.entries(v);
  return e.length ? `[${e.map(([k, x]) => `${q(k)} => ${phpFlat(x)}`).join(", ")}]` : "new stdClass()";
}

function php(v, ind = "") {
  if (v && typeof v === "object") {
    const one = phpFlat(v);
    if (one.length + ind.length <= 72) return one;
  }
  const q = (s) => `'${String(s).replace(/\\/g, "\\\\").replace(/'/g, "\\'")}'`;
  if (v === null) return "null";
  if (typeof v === "boolean") return String(v);
  if (typeof v === "number") return String(v);
  if (typeof v === "string") return q(v);
  const n = ind + "    ";
  if (Array.isArray(v)) return v.length ? `[\n${v.map((x) => n + php(x, n)).join(",\n")},\n${ind}]` : "[]";
  const e = Object.entries(v);
  // An empty object must stay an object in JSON.
  return e.length ? `[\n${e.map(([k, x]) => `${n}${q(k)} => ${php(x, n)}`).join(",\n")},\n${ind}]` : "new stdClass()";
}

const csMethod = { GET: "Get", POST: "Post", PUT: "Put", PATCH: "Patch", DELETE: "Delete" };

/** Code for one request in every language. */
export function snippets(r) {
  const { method, url, body, idempotent, file, download } = r;
  const hasJSON = body !== undefined && !file;
  const out = {};

  // cURL
  {
    const lines = [`curl -X ${method} "${url}"`, `  -H "X-Sooquna-Access-Token: $SOOQUNA_TOKEN"`];
    if (idempotent) lines.push(`  -H "Idempotency-Key: $(uuidgen)"`);
    if (hasJSON) lines.push(`  -H "Content-Type: application/json"`, `  -d '${json(body).replace(/'/g, "'\\''")}'`);
    if (file) lines.push(`  -H "Content-Type: ${file.content_type}"`, `  --data-binary @${file.name}`);
    if (download) lines.push(`  -o ${download}`);
    out.curl = lines.join(" \\\n");
  }

  // Node (fetch, Node 18+)
  {
    const h = [`"X-Sooquna-Access-Token": process.env.SOOQUNA_TOKEN`];
    if (idempotent) h.push(`"Idempotency-Key": crypto.randomUUID()`);
    if (hasJSON) h.push(`"Content-Type": "application/json"`);
    if (file) h.push(`"Content-Type": "${file.content_type}"`);
    const pre = file ? `import { readFile, writeFile } from "node:fs/promises";\n\n` : download ? `import { writeFile } from "node:fs/promises";\n\n` : "";
    let opts = `  method: "${method}",\n  headers: {\n    ${h.join(",\n    ")},\n  },`;
    if (hasJSON) opts += `\n  body: JSON.stringify(${indentLines(json(body), "  ")}),`;
    if (file) opts += `\n  body: await readFile("${file.name}"),`;
    let tail = download
      ? `await writeFile("${download}", Buffer.from(await res.arrayBuffer()));`
      : `const data = await res.json();\nconsole.log(data);`;
    out.node = `${pre}const res = await fetch("${url}", {\n${opts}\n});\nif (!res.ok) throw new Error(\`\${res.status}: \${await res.text()}\`);\n${tail}`;
  }

  // Python (requests)
  {
    const h = [`"X-Sooquna-Access-Token": os.environ["SOOQUNA_TOKEN"]`];
    if (idempotent) h.push(`"Idempotency-Key": str(uuid.uuid4())`);
    if (file) h.push(`"Content-Type": "${file.content_type}"`);
    const imports = ["os", ...(idempotent ? ["uuid"] : [])].join(", ");
    let args = `    "${url}",\n    headers={\n        ${h.join(",\n        ")},\n    },`;
    if (hasJSON) args += `\n    json=${py(body, "    ")},`;
    if (file) args += `\n    data=open("${file.name}", "rb"),`;
    const tail = download ? `with open("${download}", "wb") as f:\n    f.write(res.content)` : `print(res.json())`;
    out.python = `import ${imports}\nimport requests\n\nres = requests.${method.toLowerCase()}(\n${args}\n)\nres.raise_for_status()\n${tail}`;
  }

  // PHP (cURL extension)
  {
    const h = [`'X-Sooquna-Access-Token: ' . getenv('SOOQUNA_TOKEN')`];
    if (idempotent) h.push(`'Idempotency-Key: ' . bin2hex(random_bytes(16))`);
    if (hasJSON) h.push(`'Content-Type: application/json'`);
    if (file) h.push(`'Content-Type: ${file.content_type}'`);
    const opts = [`CURLOPT_CUSTOMREQUEST => '${method}'`, `CURLOPT_HTTPHEADER => [\n        ${h.join(",\n        ")},\n    ]`, `CURLOPT_RETURNTRANSFER => true`];
    if (hasJSON) opts.push(`CURLOPT_POSTFIELDS => json_encode(${php(body, "    ")}, JSON_UNESCAPED_UNICODE)`);
    if (file) opts.push(`CURLOPT_POSTFIELDS => file_get_contents('${file.name}')`);
    const tail = download
      ? `file_put_contents('${download}', $response);`
      : `$data = json_decode($response, true);\nprint_r($data);`;
    out.php = `<?php\n$ch = curl_init('${url}');\ncurl_setopt_array($ch, [\n    ${opts.join(",\n    ")},\n]);\n$response = curl_exec($ch);\n$status = curl_getinfo($ch, CURLINFO_RESPONSE_CODE);\nif ($status >= 300) {\n    throw new RuntimeException(\"$status: $response\");\n}\n${tail}`;
  }

  // Go (net/http)
  {
    const imports = ["fmt", "io", "net/http", "os"];
    let bodyExpr = "nil";
    let pre = "";
    if (hasJSON) {
      imports.push("strings");
      const raw = json(body);
      pre = raw.includes("`") ? `\tbody := ${JSON.stringify(raw)}\n` : "\tbody := `" + raw + "`\n";
      bodyExpr = "strings.NewReader(body)";
    }
    if (file) {
      pre = `\tf, err := os.Open("${file.name}")\n\tif err != nil {\n\t\tpanic(err)\n\t}\n\tdefer f.Close()\n`;
      bodyExpr = "f";
    }
    if (idempotent) imports.push("github.com/google/uuid");
    const hdr = [`\treq.Header.Set("X-Sooquna-Access-Token", os.Getenv("SOOQUNA_TOKEN"))`];
    if (idempotent) hdr.push(`\treq.Header.Set("Idempotency-Key", uuid.NewString())`);
    if (hasJSON) hdr.push(`\treq.Header.Set("Content-Type", "application/json")`);
    if (file) hdr.push(`\treq.Header.Set("Content-Type", "${file.content_type}")`);
    const tail = download
      ? `\tout, err := os.Create("${download}")\n\tif err != nil {\n\t\tpanic(err)\n\t}\n\tdefer out.Close()\n\tio.Copy(out, res.Body)`
      : `\tdata, _ := io.ReadAll(res.Body)\n\tfmt.Println(string(data))`;
    const std = imports.filter((i) => !i.includes(".")).sort();
    const ext = imports.filter((i) => i.includes("."));
    const imp = `import (\n${std.map((i) => `\t"${i}"`).join("\n")}${ext.length ? "\n\n" + ext.map((i) => `\t"${i}"`).join("\n") : ""}\n)`;
    const goBody = bodyExpr;
    out.go = `package main\n\n${imp}\n\nfunc main() {\n${pre}\treq, err := http.NewRequest("${method}", "${url}", ${goBody})\n\tif err != nil {\n\t\tpanic(err)\n\t}\n${hdr.join("\n")}\n\tres, err := http.DefaultClient.Do(req)\n\tif err != nil {\n\t\tpanic(err)\n\t}\n\tdefer res.Body.Close()\n\tif res.StatusCode >= 300 {\n\t\tdata, _ := io.ReadAll(res.Body)\n\t\tpanic(fmt.Sprintf("%d: %s", res.StatusCode, data))\n\t}\n${tail}\n}`;
  }

  // C# (HttpClient, .NET 7+)
  {
    const lines = [
      `using System.Text;`,
      ``,
      `using var client = new HttpClient();`,
      `var req = new HttpRequestMessage(HttpMethod.${csMethod[method]}, "${url}");`,
      `req.Headers.Add("X-Sooquna-Access-Token", Environment.GetEnvironmentVariable("SOOQUNA_TOKEN"));`,
    ];
    if (idempotent) lines.push(`req.Headers.Add("Idempotency-Key", Guid.NewGuid().ToString());`);
    if (hasJSON) lines.push(`req.Content = new StringContent("""\n${json(body)}\n""", Encoding.UTF8, "application/json");`);
    if (file) {
      lines.push(`req.Content = new ByteArrayContent(await File.ReadAllBytesAsync("${file.name}"));`);
      lines.push(`req.Content.Headers.ContentType = new("${file.content_type}");`);
    }
    lines.push(`var res = await client.SendAsync(req);`);
    lines.push(`if (!res.IsSuccessStatusCode) throw new Exception($"{(int)res.StatusCode}: {await res.Content.ReadAsStringAsync()}");`);
    lines.push(download ? `await File.WriteAllBytesAsync("${download}", await res.Content.ReadAsByteArrayAsync());` : `Console.WriteLine(await res.Content.ReadAsStringAsync());`);
    out.csharp = lines.join("\n");
  }
  return out;
}

// ---------- pages ----------

const mdx = (s = "") => String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;").replace(/\{/g, "&#123;").replace(/\}/g, "&#125;");
const cell = (s = "") => mdx(s).replace(/\|/g, "\\|").replace(/\n/g, " ");
const fence = (lang, code, title) => {
  const ticks = code.includes("```") ? "````" : "```";
  return `${ticks}${lang}${title ? ` title="${title}"` : ""}\n${code}\n${ticks}`;
};
const slug = (s) => s.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "");
const tagTitle = (t) => t.replace(/_/g, " ").replace(/^\w/, (c) => c.toUpperCase());
const LANGS = [
  ["curl", "cURL", "bash"],
  ["node", "Node.js", "js"],
  ["python", "Python", "python"],
  ["php", "PHP", "php"],
  ["go", "Go", "go"],
  ["csharp", "C#", "csharp"],
];

export async function apiReference(root) {
  const apiDir = join(root, "../../api");
  const name = (await readdir(apiDir)).filter((f) => /^public-admin-\d{4}-\d{2}\.json$/.test(f)).sort().pop();
  const doc = JSON.parse(await readFile(join(apiDir, name), "utf8"));
  const version = doc.info.version;
  const raw = yaml.load(await readFile(join(apiDir, `examples/admin-${version}.yaml`), "utf8"));
  const examples = Object.entries(raw).map(([key, v]) => ({ key, ...v }));
  const byKey = Object.fromEntries(examples.filter((e) => !e.key.includes("__")).map((e) => [e.key, e]));
  let responses = {};
  try {
    responses = JSON.parse(await readFile(join(apiDir, `examples/testdata/admin-${version}.responses.json`), "utf8"));
  } catch {}
  const resolve = resolver(examples, responses);
  const base = `${BASE}/${version}`;

  const tags = new Map((doc.tags ?? []).map((t) => [t.name, { ...t, ops: [] }]));
  for (const [path, item] of Object.entries(doc.paths)) {
    for (const [m, op] of Object.entries(item)) {
      const method = m.toUpperCase();
      const key = `${method} ${path}`;
      const ex = byKey[key] ?? { summary: key };
      const tag = op.tags?.[0] ?? "other";
      if (!tags.has(tag)) tags.set(tag, { name: tag, ops: [] });
      tags.get(tag).ops.push({ method, path, key, scope: op["x-sooquna-scope"] ?? "", ex });
    }
  }
  // Operations in the examples file's order (create, read, update, delete).
  const order = new Map(examples.map((e, i) => [e.key, i]));
  const pages = new Map();
  const index = [];
  const requests = []; // every example request, for checking the snippets
  for (const t of [...tags.values()].filter((t) => t.ops.length).sort((a, b) => a.name.localeCompare(b.name))) {
    t.ops.sort((a, b) => (order.get(a.key) ?? 1e9) - (order.get(b.key) ?? 1e9));
    const title = tagTitle(t.name);
    const file = slug(t.name);
    const parts = [];
    const seen = new Map();
    for (const op of t.ops) {
      const ex = op.ex;
      let anchor = slug(ex.summary);
      seen.set(anchor, (seen.get(anchor) ?? 0) + 1);
      if (seen.get(anchor) > 1) anchor += `-${seen.get(anchor)}`;
      op.anchor = anchor;
      // URL with sample path parameters and the query.
      const params = Object.fromEntries((op.path.match(/\{(\w+)\}/g) ?? []).map((p) => p.slice(1, -1)).map((p) => [p, ex.params?.[p] !== undefined ? resolve(ex.params[p]) : sampleID(`${op.path}:${p}`)]));
      let path = op.path;
      for (const [k, v] of Object.entries(params)) path = path.replace(`{${k}}`, String(v));
      const query = ex.query ? Object.fromEntries(Object.entries(resolve(ex.query)).map(([k, v]) => [k, String(v)])) : null;
      const url = base + path + (query ? "?" + new URLSearchParams(query).toString() : "");
      const body = ex.body !== undefined ? resolve(ex.body) : undefined;
      const code = snippets({ method: op.method, url, body, idempotent: !!ex.idempotent, file: ex.file, download: ex.download });
      requests.push({ key: op.key, method: op.method, url, body, idempotent: !!ex.idempotent, file: ex.file, download: ex.download, code });

      const meta = [`<code class="sq-method sq-${op.method.toLowerCase()}">${op.method}</code> \`${op.path}\``];
      meta.push(op.scope ? `Scope: \`${op.scope}\`` : "Any token");
      if (ex.idempotent) meta.push("Needs an `Idempotency-Key` header");
      const sec = [`## ${mdx(ex.summary)}`, meta.join(" · ")];
      if (ex.description) sec.push(mdx(ex.description));
      const rows = [
        ...Object.keys(params).map((p) => `| \`${p}\` | path | ${cell(p === "id" ? "The resource's ID." : `The ${p.replace(/_id$/, "").replace(/_/g, " ")} ID.`)} |`),
        ...Object.keys(ex.query ?? {}).map((q) => `| \`${q}\` | query | ${cell(String(ex.query[q]).startsWith("$") ? "An ID, as in the example." : `For example \`${String(ex.query[q])}\`.`)} |`),
      ];
      if (rows.length) sec.push(`| Parameter | In | Description |\n| --- | --- | --- |\n${rows.join("\n")}`);
      sec.push(
        `<Tabs syncKey="api-lang">\n${LANGS.map(([k, label, lang]) => `<TabItem label="${label}">\n\n${fence(lang, code[k])}\n\n</TabItem>`).join("\n")}\n</Tabs>`,
      );
      const res = responses[op.key];
      if (res) {
        sec.push(`<details>\n<summary>Response ${res.status}</summary>\n\n${fence("json", json(res.body))}\n\n</details>`);
      }
      parts.push(sec.join("\n\n"));
    }
    const intro = t.description ? mdx(t.description) : `Endpoints for ${title.toLowerCase()}.`;
    const body =
      `---\ntitle: ${JSON.stringify(title)}\ndescription: ${JSON.stringify(`Admin API ${version}: ${t.description ?? title}`)}\n---\n` +
      `{/* Generated by web/marketing/scripts/docs-api.mjs from api/. Edit those files, not this one. */}\n\n` +
      `import { Tabs, TabItem } from "@astrojs/starlight/components";\n\n` +
      `${intro} Every example sets \`SOOQUNA_TOKEN\` from the environment; see [authentication](/docs/api#admin-api). Responses are from a test store, cut to two items per list.\n\n` +
      `| Endpoint | Method | Path |\n| --- | --- | --- |\n${t.ops.map((o) => `| [${cell(o.ex.summary)}](#${o.anchor}) | ${o.method} | \`${o.path}\` |`).join("\n")}\n\n` +
      parts.join("\n\n") +
      "\n";
    pages.set(`api/admin/${file}.mdx`, body);
    index.push({ title, file, description: t.description, count: t.ops.length });
  }
  const intro = `Every endpoint of the Admin API version ${version}, with code in cURL, Node.js, Python, PHP, Go and C#. Generated from the OpenAPI document and examples that run against a real store in Sooquna's tests.`;
  pages.set(
    "api/admin/index.mdx",
    `---\ntitle: ${JSON.stringify(`Admin API ${version}`)}\ndescription: ${JSON.stringify(intro)}\n---\n` +
      `{/* Generated by web/marketing/scripts/docs-api.mjs from api/. */}\n\n${mdx(intro)}\n\n` +
      `Base URL: \`${base}\`. Download the [OpenAPI 3.1 document](/docs/api/admin-${version}.json) to generate a client. Authentication, rate limits, idempotency and webhooks are in the [API overview](/docs/api).\n\n` +
      `| Resource | Endpoints | |\n| --- | --- | --- |\n${index.map((i) => `| [${i.title}](/docs/api/admin/${i.file}) | ${i.count} | ${cell(i.description ?? "")} |`).join("\n")}\n`,
  );
  const sidebar = {
    label: "Admin API reference",
    translations: { ar: "مرجع واجهة الإدارة" },
    collapsed: true,
    items: [{ label: "All resources", translations: { ar: "كل الموارد" }, link: "/docs/api/admin" }, ...index.map((i) => ({ label: i.title, link: `/docs/api/admin/${i.file}` }))],
  };
  return { pages, sidebar, version, openapi: JSON.stringify(doc), requests };
}
