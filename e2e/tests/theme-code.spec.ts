import { expect, test } from "../fixtures";
import { env } from "../lib/env";

// The code editor: an edit to the live theme is on the storefront at once,
// and restoring the file's older version takes it back off.
test("code editor: save, then restore the older version", async ({ ownShop: shop, page: shopper }) => {
  const themes = await shop.call<{ data: { id: string; role: string }[] }>("GET", `/admin/v1/stores/${shop.store.id}/themes`);
  const live = themes.data.find((t) => t.role === "main")!;
  const marker = `e2e-marker-${Date.now().toString(36)}`;
  const storefront = async () => (await (await shopper.goto(`${shop.store.url}/`))!.text()).includes(marker);

  const editor = await shop.ctx.newPage();
  await editor.goto(`${env.admin}/editor/${shop.store.handle}/themes/${live.id}/code`);
  await editor.getByPlaceholder("Filter files").fill("theme.liquid");
  await editor.getByText("theme.liquid", { exact: true }).first().click();
  await expect(editor.getByText("layout/theme.liquid").first()).toBeVisible();

  const code = editor.locator(".cm-content");
  await code.click();
  await editor.keyboard.press("ControlOrMeta+Home");
  await editor.keyboard.type(`{%- comment -%}${marker}{%- endcomment -%}<!-- ${marker} -->\n`);
  await editor.getByRole("button", { name: "Save", exact: true }).click();
  await expect(editor.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
  await expect.poll(storefront, { timeout: 10_000, message: "the edit is live" }).toBe(true);

  await editor.getByRole("button", { name: "Older versions" }).click();
  // The file as installed is the older version.
  const history = editor.getByRole("dialog");
  await history.getByText(/\d+(\.\d+)? KB/).filter({ hasNotText: "Current" }).last().click();
  await editor.getByRole("button", { name: "Restore this version" }).click();
  await expect(editor.getByText("Version restored")).toBeVisible();
  await expect.poll(storefront, { timeout: 10_000, message: "the restore is live" }).toBe(false);
});
