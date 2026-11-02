import { expect, test } from "../fixtures";
import { env } from "../lib/env";

// The visual editor: drag a section to a new place, edit a block's text,
// save, and the live storefront shows both.
test("visual editor: drag, edit, save", async ({ ownShop: shop, page: shopper }) => {
  const themes = await shop.call<{ data: { id: string; role: string }[] }>("GET", `/admin/v1/stores/${shop.store.id}/themes`);
  const live = themes.data.find((t) => t.role === "main")!;
  const heading = `Fresh from our kitchen ${Date.now().toString(36)}`;

  const ed = await shop.ctx.newPage();
  await ed.goto(`${env.admin}/editor/${shop.store.handle}/themes/${live.id}/customize`);
  const order = () => ed.getByRole("button", { name: /^Drag (Image banner|Testimonials)$/ }).evaluateAll((els) => els.map((e) => e.getAttribute("aria-label")));
  await expect.poll(order).toEqual(["Drag Image banner", "Drag Testimonials"]);

  // Drag Testimonials above the Image banner (dnd-kit needs a moving pointer).
  const from = (await ed.getByRole("button", { name: "Drag Testimonials" }).boundingBox())!;
  const to = (await ed.getByRole("button", { name: "Drag Image banner" }).boundingBox())!;
  await ed.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
  await ed.mouse.down();
  await ed.mouse.move(to.x + to.width / 2, to.y + 2, { steps: 15 });
  await ed.mouse.move(to.x + to.width / 2, to.y - 2, { steps: 5 });
  await ed.mouse.up();
  await expect.poll(order).toEqual(["Drag Testimonials", "Drag Image banner"]);

  // Edit the banner's heading block.
  await ed.getByText("Image banner", { exact: true }).click();
  await ed.getByText(/^Effortless pieces for/).first().click();
  const field = ed.locator("aside").last().locator("input, textarea, [contenteditable=true]").first();
  await field.fill(heading);
  await expect(ed.frameLocator("iframe").getByText(heading)).toBeVisible();

  await ed.getByRole("button", { name: "Save", exact: true }).click();
  await expect(ed.getByRole("button", { name: "Save", exact: true })).toBeDisabled();

  const html = await (await shopper.goto(`${shop.store.url}/`))!.text();
  expect(html).toContain(heading);
  expect(html.indexOf('class="stars"'), "testimonials now come before the banner").toBeLessThan(html.indexOf(heading));
});
