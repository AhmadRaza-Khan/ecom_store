// Formats CSS, JS and JSON with Prettier off the main thread (specs 19 §1).
// Liquid has no formatter yet.
import * as prettier from "prettier/standalone";
import * as babel from "prettier/plugins/babel";
import * as estree from "prettier/plugins/estree";
import * as postcss from "prettier/plugins/postcss";

type Req = { id: number; path: string; code: string };

self.onmessage = async (e: MessageEvent<Req>) => {
  const { id, path, code } = e.data;
  const parser = path.endsWith(".css") ? "css" : path.endsWith(".js") ? "babel" : path.endsWith(".json") ? "json" : null;
  try {
    if (!parser) throw new Error("unsupported");
    const out = await prettier.format(code, { parser, plugins: [babel, estree, postcss], printWidth: 120 });
    self.postMessage({ id, code: out });
  } catch (err) {
    self.postMessage({ id, error: (err as Error).message.split("\n")[0] });
  }
};
