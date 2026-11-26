import { expect, test } from "../fixtures";
import { waitForMail } from "../lib/mailpit";
import { openAdmin } from "../lib/merchant";

// specs-v2/59 §4: "Contact support" in the help panel reaches the support
// inbox with the store, the page and the person attached, and replying
// answers the staff member. (The help articles themselves come from the
// website; web/admin src/lib/help.test.ts checks every page links to one.)
const inbox = process.env.E2E_SUPPORT_INBOX || "support@sooquna.test";

test("staff contact support from the help panel @smoke", async ({ shop }) => {
  const admin = await openAdmin(shop.ctx, shop.store.handle, "/orders");
  await admin.getByRole("button", { name: "Help", exact: true }).first().click();
  const panel = admin.getByRole("dialog", { name: "Help" });
  await panel.getByRole("button", { name: "Contact support" }).click();
  await panel.getByLabel("Topic").selectOption("orders");
  await panel.getByLabel("Subject").fill("Can't find an order");
  await panel.getByLabel("How can we help?").fill("A customer says they ordered yesterday but I can't see it.");
  await panel.getByRole("button", { name: "Send to support" }).click();
  await expect(panel.getByText("Sent. We'll reply by email.")).toBeVisible();
  const ref = (await panel.getByText(/Your reference is SQ-/).textContent())!.match(/SQ-[A-Z0-9]{6}/)![0];

  const mail = await waitForMail(inbox, new RegExp(ref));
  expect(mail.Subject).toContain("Can't find an order");
  expect(mail.Text).toContain(shop.store.handle);
  expect(mail.Text).toContain(`/store/${shop.store.handle}/orders`);
  expect(mail.Text).toContain(shop.merchant.email);
});
