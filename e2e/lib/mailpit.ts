import { expect, request } from "@playwright/test";
import { env } from "./env";

// Mailpit (local and CI) catches every email the platform sends.
export type Mail = { ID: string; Subject: string; To: { Address: string }[]; Text: string; HTML: string };

export async function waitForMail(to: string, subject: RegExp, opts: { timeout?: number } = {}): Promise<Mail> {
  const api = await request.newContext({ baseURL: env.mailpit });
  let found: Mail | undefined;
  await expect.poll(async () => {
    const res = await api.get(`/api/v1/search?query=${encodeURIComponent(`to:"${to}"`)}`);
    if (!res.ok()) return false;
    const list = (await res.json()).messages as { ID: string; Subject: string }[];
    const hit = list.find((m) => subject.test(m.Subject));
    if (!hit) return false;
    found = await (await api.get(`/api/v1/message/${hit.ID}`)).json();
    return true;
  }, { timeout: opts.timeout ?? 45_000, message: `an email to ${to} matching ${subject}` }).toBe(true);
  await api.dispose();
  return found!;
}

// linkIn returns the first link in an email whose URL matches.
export function linkIn(mail: Mail, match: RegExp): string {
  const links = [...(mail.HTML || mail.Text).matchAll(/https?:\/\/[^\s"'<>]+/g)].map((m) => m[0].replace(/&amp;/g, "&"));
  const link = links.find((l) => match.test(l));
  if (!link) throw new Error(`no link matching ${match} in "${mail.Subject}": ${links.join(", ")}`);
  return link;
}
