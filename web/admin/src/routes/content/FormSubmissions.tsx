import { Fragment, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Mail } from "lucide-react";
import { api, download, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Submission } from "../../lib/content";
import { Badge, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Page, Skeleton, useToast } from "../../components/ui";
import { useSelection } from "./shared";

// Content > Form submissions: messages from the storefront contact form.
export function FormSubmissions() {
  const { t, relative } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [spam, setSpam] = useState(false);
  const [openId, setOpenId] = useState<string | null>(null);
  const sel = useSelection();
  const list = useQuery({ queryKey: ["store", id, "form-submissions", spam], enabled: !!id,
    queryFn: () => api<{ data: Submission[]; total: number; unread: number }>(storePath(id!, `/form-submissions?limit=250${spam ? "&spam=true" : ""}`)) });
  const mark = useMutation({
    mutationFn: ({ ids, action }: { ids: string[]; action: "read" | "unread" | "delete" }) => api(storePath(id!, "/form-submissions/mark"), { body: { ids, action } }),
    onSuccess: (_, v) => { if (v.action === "delete") sel.clear(); qc.invalidateQueries({ queryKey: ["store", id, "form-submissions"] }); },
    onError: (e) => toast(e.message, true),
  });
  const rows = list.data?.data ?? [];
  const open = (s: Submission) => {
    setOpenId(openId === s.id ? null : s.id);
    if (!s.read_at) mark.mutate({ ids: [s.id], action: "read" });
  };
  return (
    <Page title={t("forms.title")} actions={<Button onClick={() => download(storePath(id!, "/form-submissions/export"), "form-submissions.csv").catch((e) => toast(e.message, true))}>{t("forms.export")}</Button>}>
      <Card>
        <div className="-m-5">
          <div className="flex items-center gap-1 border-b border-stone-200 p-3">
            {[false, true].map((s) => (
              <button key={String(s)} type="button" aria-pressed={spam === s} onClick={() => { setSpam(s); sel.clear(); }}
                className={cx("h-8 rounded-md px-3 text-sm", spam === s ? "bg-stone-100 font-medium text-stone-900" : "text-stone-600 hover:bg-stone-50")}>
                {t(s ? "forms.spam" : "forms.inbox")}</button>
            ))}
            {!spam && (list.data?.unread ?? 0) > 0 && <span className="ms-auto text-xs text-stone-500">{t("forms.unread", { count: list.data!.unread })}</span>}
          </div>
          {sel.sel.size > 0 && (
            <div className="flex flex-wrap items-center gap-2 border-b border-stone-200 bg-stone-50 px-4 py-2 text-sm">
              <span className="font-medium">{t("pages.selected", { count: sel.sel.size })}</span>
              <Button onClick={() => mark.mutate({ ids: [...sel.sel], action: "read" })}>{t("forms.mark_read")}</Button>
              <Button onClick={() => mark.mutate({ ids: [...sel.sel], action: "unread" })}>{t("forms.mark_unread")}</Button>
              <Button variant="critical" onClick={async () => {
                if (await confirmDialog({ title: t("forms.delete_confirm", { count: sel.sel.size }), confirmLabel: t("common.delete"), tone: "critical" })) mark.mutate({ ids: [...sel.sel], action: "delete" });
              }}>{t("forms.delete")}</Button>
            </div>
          )}
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div>
            : rows.length === 0 ? <EmptyState title={t("forms.empty_title")} body={t("forms.empty_body")} icon={<Mail className="size-5" strokeWidth={1.75} />} /> : (
              <ul className="divide-y divide-stone-100">
                {rows.map((s) => (
                  <li key={s.id} className={cx(!s.read_at && "bg-sky-50/50")}>
                    <div className="flex items-start gap-3 px-4 py-3 text-sm">
                      <input type="checkbox" className="mt-1" aria-label={s.email} checked={sel.has(s.id)} onChange={() => sel.toggle(s.id)} />
                      <button type="button" className="min-w-0 flex-1 text-start" onClick={() => open(s)} aria-expanded={openId === s.id}>
                        <div className="flex items-center gap-2">
                          <span className={cx("truncate", !s.read_at && "font-semibold")}>{s.name || s.email}</span>
                          {s.name && <span className="truncate text-stone-500" dir="ltr">{s.email}</span>}
                          <span className="ms-auto shrink-0 text-xs text-stone-500">{relative(s.created_at)}</span>
                        </div>
                        {openId !== s.id && <p className="truncate text-stone-600">{s.body}</p>}
                      </button>
                    </div>
                    {openId === s.id && (
                      <div className="space-y-3 px-11 pb-4 text-sm">
                        <p className="whitespace-pre-line break-words">{s.body}</p>
                        {(s.phone || Object.keys(s.fields).length > 0) && (
                          <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-stone-600">
                            {s.phone && <><dt>{t("forms.phone")}</dt><dd dir="ltr" className="text-start">{s.phone}</dd></>}
                            {Object.entries(s.fields).map(([k, v]) => <Fragment key={k}><dt className="capitalize">{k.replace(/_/g, " ")}</dt><dd>{v}</dd></Fragment>)}
                          </dl>
                        )}
                        <div className="flex flex-wrap items-center gap-2">
                          <a href={`mailto:${s.email}`}><Button variant="primary"><Mail className="size-4" />{t("forms.reply")}</Button></a>
                          <Button onClick={() => mark.mutate({ ids: [s.id], action: "unread" })}>{t("forms.mark_unread")}</Button>
                          {s.page_url && <Badge>{t("forms.from_page", { page: s.page_url })}</Badge>}
                        </div>
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            )}
        </div>
      </Card>
    </Page>
  );
}
