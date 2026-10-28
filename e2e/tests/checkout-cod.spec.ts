import { expect, test } from "../fixtures";
import { addToCart, buyer, checkoutCOD } from "../lib/buyer";
import { waitForMail } from "../lib/mailpit";
import { openAdmin } from "../lib/merchant";

// A buyer orders with cash on delivery; the merchant ships it, collects the
// cash and refunds part of it. Each step sends the buyer the right email.
test("cash on delivery: order, ship, collect, refund @smoke", async ({ shop, browser }) => {
  const b = buyer("cod");
  const shopper = await browser.newContext({ ignoreHTTPSErrors: true });
  const page = await shopper.newPage();
  await addToCart(page, shop.store.url, shop.product.handle);
  const order = await checkoutCOD(page, shop.store.url, b);
  await expect(page.getByText(/Thank you/i).first()).toBeVisible();
  await expect(page.getByText("Kunafa Tray").first()).toBeVisible();
  await expect(page.getByText(/QAR\s*100/).first()).toBeVisible(); // 85 + 15 delivery
  await shopper.close();

  const confirmation = await waitForMail(b.email, new RegExp(`Order ${order} confirmed`));
  expect(confirmation.Text || confirmation.HTML).toContain("Kunafa Tray");

  // The merchant finds the order in the admin.
  const admin = await openAdmin(shop.ctx, shop.store.handle, "/orders");
  await admin.getByText(order, { exact: true }).first().click();
  await expect(admin.getByRole("heading", { name: new RegExp(order) })).toBeVisible();
  await expect(admin.getByText(b.email).first()).toBeVisible();

  // Cash orders wait for the buyer to confirm; the merchant confirms by phone.
  await expect(admin.getByText("Awaiting customer confirmation")).toBeVisible();
  await admin.getByRole("button", { name: "Mark as confirmed" }).click();
  await expect(admin.getByText("Awaiting customer confirmation")).toBeHidden();

  // Ship it with tracking; the buyer hears it's on the way.
  await admin.getByText("Fulfill items", { exact: true }).click();
  await admin.getByLabel("Tracking number").fill("QA123456789");
  await admin.getByRole("button", { name: /Fulfill 1 item/ }).click();
  await admin.waitForURL(/\/orders\/[0-9a-f-]{36}$/);
  await expect(admin.getByText(/Fulfilled/).first()).toBeVisible();
  const shipped = await waitForMail(b.email, new RegExp(`Your order ${order} is on the way`));
  expect(shipped.Text || shipped.HTML).toContain("QA123456789");

  // The courier brings the cash back.
  await admin.getByRole("button", { name: "Mark cash as collected" }).click();
  await admin.getByRole("dialog").getByRole("button", { name: "Mark as paid" }).click();
  await expect(admin.getByText(/^Paid$/).first()).toBeVisible();

  // Refund the delivery charge only.
  await admin.getByRole("button", { name: "Refund", exact: true }).click();
  await admin.getByLabel("Shipping amount").fill("15");
  await admin.getByLabel("Refund amount").fill("15");
  await admin.getByRole("button", { name: /Refund QAR\s*15/ }).click();
  await admin.waitForURL(/\/orders\/[0-9a-f-]{36}$/);
  await expect(admin.getByText(/Partially refunded/).first()).toBeVisible();
  await waitForMail(b.email, new RegExp(`Refund for order ${order}`));
});
