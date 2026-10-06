import { useEffect, useRef, useState } from "react";
import { EditorContent, useEditor, type Editor } from "@tiptap/react";
import StarterKit from "@tiptap/starter-kit";
import TextAlign from "@tiptap/extension-text-align";
import Placeholder from "@tiptap/extension-placeholder";
import { cx } from "./ui";

// RichText is the description editor (specs 08: sanitized TipTap HTML; the
// server sanitizes again). Loaded lazily: it's the heaviest admin component.
export default function RichText({ value, onChange, placeholder, label }: { value: string; onChange: (html: string) => void; placeholder?: string; label: string }) {
  // Options must keep the same identity across renders: TipTap re-applies
  // changed options to the view on every render, which moved the cursor into
  // this editor whenever the parent re-rendered (typing in another field).
  const onChangeRef = useRef(onChange);
  onChangeRef.current = onChange;
  const [options] = useState(() => ({
    extensions: [
      // StarterKit (v3) includes Link; configure it here rather than adding it twice.
      StarterKit.configure({
        heading: { levels: [2, 3, 4] },
        link: { openOnClick: false, autolink: true, HTMLAttributes: { rel: "noopener noreferrer nofollow" } },
      }),
      TextAlign.configure({ types: ["heading", "paragraph"] }),
      Placeholder.configure({ placeholder }),
    ],
    content: value,
    editorProps: { attributes: { class: "prose-sm min-h-40 px-3 py-2 focus:outline-none", "aria-label": label, dir: "auto" } },
    onUpdate: ({ editor }: { editor: Editor }) => onChangeRef.current(editor.isEmpty ? "" : editor.getHTML()),
  }));
  const editor = useEditor(options);
  // External resets (discard, reload) replace the content.
  // (StrictMode mounts twice in development: the first editor is destroyed and
  // touching it throws, so skip destroyed instances.)
  useEffect(() => {
    if (!editor || editor.isDestroyed) return;
    if (value !== editor.getHTML() && !(value === "" && editor.isEmpty)) editor.commands.setContent(value, { emitUpdate: false });
  }, [value, editor]);
  if (!editor || editor.isDestroyed) return <div className="min-h-40 rounded-lg border border-stone-300" />;

  const btn = (label: string, active: boolean, run: () => void, title: string) => (
    <button type="button" title={title} aria-label={title} aria-pressed={active} onClick={run}
      className={cx("rounded px-2 py-1 text-sm hover:bg-stone-200", active && "bg-stone-200 font-semibold")}>{label}</button>
  );
  const c = { toggleBold: () => editor.chain().focus().toggleBold(), toggleItalic: () => editor.chain().focus().toggleItalic(),
    toggleHeading: (o: { level: 2 | 3 }) => editor.chain().focus().toggleHeading(o), toggleBulletList: () => editor.chain().focus().toggleBulletList(),
    toggleOrderedList: () => editor.chain().focus().toggleOrderedList(), toggleBlockquote: () => editor.chain().focus().toggleBlockquote(),
    unsetLink: () => editor.chain().focus().unsetLink(), setLink: (o: { href: string }) => editor.chain().focus().setLink(o),
    setTextAlign: (a: string) => editor.chain().focus().setTextAlign(a) };
  return (
    <div className="rounded-lg border border-stone-300 bg-white focus-within:border-stone-500 focus-within:ring-2 focus-within:ring-stone-200">
      <div className="flex flex-wrap gap-0.5 border-b border-stone-200 p-1" role="toolbar">
        {btn("B", editor.isActive("bold"), () => c.toggleBold().run(), "Bold")}
        {btn("I", editor.isActive("italic"), () => c.toggleItalic().run(), "Italic")}
        {btn("H2", editor.isActive("heading", { level: 2 }), () => c.toggleHeading({ level: 2 }).run(), "Heading")}
        {btn("H3", editor.isActive("heading", { level: 3 }), () => c.toggleHeading({ level: 3 }).run(), "Subheading")}
        {btn("•", editor.isActive("bulletList"), () => c.toggleBulletList().run(), "Bulleted list")}
        {btn("1.", editor.isActive("orderedList"), () => c.toggleOrderedList().run(), "Numbered list")}
        {btn("❝", editor.isActive("blockquote"), () => c.toggleBlockquote().run(), "Quote")}
        {btn("🔗", editor.isActive("link"), () => {
          if (editor.isActive("link")) return c.unsetLink().run();
          const url = prompt("https://");
          if (url && /^(https?:|mailto:|tel:|\/)/.test(url)) c.setLink({ href: url }).run();
        }, "Link")}
        {btn("⇤", editor.isActive({ textAlign: "left" }), () => c.setTextAlign("left").run(), "Align left")}
        {btn("⇔", editor.isActive({ textAlign: "center" }), () => c.setTextAlign("center").run(), "Center")}
        {btn("⇥", editor.isActive({ textAlign: "right" }), () => c.setTextAlign("right").run(), "Align right")}
      </div>
      <EditorContent editor={editor} />
    </div>
  );
}
