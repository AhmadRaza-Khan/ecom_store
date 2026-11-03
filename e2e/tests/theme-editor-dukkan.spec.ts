import { expect, test } from "../fixtures";
import { env } from "../lib/env";
import type { Page } from "@playwright/test";

const drags = async (ed: Page) => ed.getByRole("button", { name: /^Drag / }).evaluateAll((els) => els.map((e) => e.getAttribute("aria-label")!));

async function dragRow(ed: Page, from: string, to: string) {
  const f = (await ed.getByRole("button", { name: from, exact: true }).first().boundingBox())!;
  const t = (await ed.getByRole("button", { name: to, exact: true }).first().boundingBox())!;
  await ed.mouse.move(f.x + f.width / 2, f.y + f.height / 2);
  await ed.mouse.down();
  await ed.mouse.move(t.x + t.width / 2, t.y + 2, { steps: 15 });
  await ed.mouse.move(t.x + t.width / 2, t.y - 2, { steps: 5 });
  await ed.mouse.up();
  await ed.waitForTimeout(800);
}

// Dukkan in the visual editor: sections and blocks move by drag and drop in
// the sidebar, in the preview and in the header group, on the home and
// product pages, and every save is accepted. (When Sufra shipped, one
// default value the editor refused made every save on its home page fail,
// so drags snapped back.)
test("visual editor: drag and drop in Dukkan", async ({ ownShop: shop }) => {
  test.setTimeout(240_000);
  const th = await shop.call<{ id: string }>("POST", `/admin/v1/stores/${shop.store.id}/themes`, { library_key: "dukkan" });
  const results: string[] = [];
  const bad: string[] = [];

  for (const tpl of ["templates/index.json", "templates/product.json"]) {
    const ed = await shop.ctx.newPage();
    ed.on("response", async (r) => {
      if (!r.url().includes("/editor/draft") || r.request().method() !== "PUT") return;
      results.push(`${r.status()}`);
      if (r.status() >= 400) bad.push(`${tpl}: ${r.status()} ${(await r.text()).slice(0, 300)}`);
    });
    await ed.goto(`${env.admin}/editor/${shop.store.handle}/themes/${th.id}/customize?template=${encodeURIComponent(tpl)}`);
    await expect.poll(async () => (await drags(ed)).length).toBeGreaterThan(5);
    const before = await drags(ed);

    // 1. Sidebar: a template section above the one before it.
    const [a, b] = tpl.includes("index") ? ["Drag Logo list", "Drag Collection list"] : ["Drag Related products", "Drag Product details tabs"];
    await dragRow(ed, a, b);
    const after = await drags(ed);
    expect(after.indexOf(a), `${tpl}: sidebar section drag`).toBeLessThan(after.indexOf(b));

    // 2. Sidebar: a block inside a section (occasion tiles / story bands).
    const owner = tpl.includes("index") ? "Slideshow" : "Product information";
    const b0 = await drags(ed);
    await ed.getByRole("button", { name: owner, exact: true }).first().locator("xpath=..").getByRole("button", { name: "Show blocks" }).click();
    await expect.poll(async () => (await drags(ed)).length).toBeGreaterThan(b0.length);
    const b1 = await drags(ed);
    const at = b1.indexOf(`Drag ${owner}`);
    const blocks = b1.slice(at + 1, at + 1 + (b1.length - b0.length));
    await dragRow(ed, blocks[1], blocks[0]);
    const b2 = await drags(ed);
    expect(b2.indexOf(blocks[1]), `${tpl}: block drag`).toBeLessThan(b2.indexOf(blocks[0]));

    // 3. Preview (home only): drag a section by its handle on the page.
    if (tpl.includes("index")) {
      const fr = ed.frameLocator("iframe");
      const secs = fr.locator("[data-section-id^='template--']");
      await expect(secs.nth(6)).toBeAttached();
      const ids0 = await secs.evaluateAll((els) => els.map((e) => (e as HTMLElement).dataset.sectionId));
      // Bring the target (the first promo) to just under the sticky header, with the source (the second) below it.
      await secs.nth(5).evaluate((el) => { window.scrollTo(0, el.getBoundingClientRect().top + window.scrollY - 220); });
      await ed.waitForTimeout(500);
      const box = (await secs.nth(6).boundingBox())!;
      await ed.mouse.move(box.x + box.width / 2, box.y + 40, { steps: 5 });
      await ed.waitForTimeout(300);
      const h = fr.getByRole("button", { name: "Drag to move" });
      await expect(h).toBeVisible();
      const hb = (await h.boundingBox())!;
      await ed.mouse.move(hb.x + hb.width / 2, hb.y + hb.height / 2, { steps: 5 });
      await ed.mouse.down();
      const t = (await secs.nth(5).boundingBox())!;
      await ed.mouse.move(t.x + t.width / 2, t.y + 12, { steps: 20 });
      await ed.mouse.up();
      await expect.poll(async () => (await secs.evaluateAll((els) => els.map((e) => (e as HTMLElement).dataset.sectionId))).join(), { timeout: 15_000 })
        .not.toBe(ids0.join());

      // 4. Header group: announcement texts.
      const hb0 = await drags(ed);
      await ed.getByRole("button", { name: "Announcement bar", exact: true }).first().locator("xpath=..").getByRole("button", { name: "Show blocks" }).click();
      await expect.poll(async () => (await drags(ed)).length).toBeGreaterThan(hb0.length);
      const hb1 = await drags(ed);
      const ai = hb1.indexOf("Drag Announcement bar");
      const ann = hb1.slice(ai + 1, ai + 3);
      await dragRow(ed, ann[1], ann[0]);
      const hb2 = await drags(ed);
      expect(hb2.indexOf(ann[1]), "announcement block drag").toBeLessThan(hb2.indexOf(ann[0]));
    }
    await ed.close();
  }
  expect(bad, "every editor save accepted").toEqual([]);
  expect(results.length).toBeGreaterThanOrEqual(6);
});
