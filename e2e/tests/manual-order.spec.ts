import { expect, test } from "../fixtures";
import { waitForMail } from "../lib/mailpit";
import { openAdmin } from "../lib/merchant";

// A phone order: the merchant builds it in the admin with a custom item,
// marks it paid, and the customer gets the tax invoice by email.
test("manual order, marked paid, emails the invoice", async ({ shop }) => {
  const email = `e2e-phone-${Date.now().toString(36)}@example.com`;
  const admin = await openAdmin(shop.ctx, shop.store.handle, "/orders/manual/new");
  await expect(admin.getByRole("heading", { name: "Create order" })).toBeVisible();

  await admin.getByText("Add custom item").click();
  const sheet = admin.getByRole("dialog");
  await sheet.getByLabel("Item name").fill("Catering platter for 10");
  await sheet.getByLabel("Price").fill("450");
  await sheet.getByLabel("Quantity").fill("2");
  await sheet.getByRole("button", { name: "Add item" }).click();
  await expect(admin.getByText("Catering platter for 10")).toBeVisible();
  await expect(admin.getByText(/QAR\s*900\.00/).first()).toBeVisible();

  await admin.getByLabel(/^Email/).fill(email);
  await admin.getByRole("button", { name: /Collect payment/ }).click();
  await admin.getByRole("menuitem", { name: "Mark as paid" }).or(admin.getByRole("button", { name: "Mark as paid" })).first().click();
  await admin.getByRole("dialog").getByRole("button", { name: "Create order" }).click();

  await admin.waitForURL(/\/orders\/[0-9a-f-]{36}$/, { timeout: 30_000 });
  const title = admin.getByRole("heading", { level: 1 });
  await expect(title).toHaveText(/#\d+/);
  const order = (await title.textContent())!.match(/#\d+/)![0];
  await expect(admin.getByText("Paid", { exact: true }).first()).toBeVisible();

  const invoice = await waitForMail(email, new RegExp(`Your invoice .+ for order ${order}`));
  expect(invoice.Text || invoice.HTML).toMatch(/invoice/i);
  await admin.reload();
  await expect(admin.getByText(/INV|Invoice\s+\S+\d/).first()).toBeVisible();
});
