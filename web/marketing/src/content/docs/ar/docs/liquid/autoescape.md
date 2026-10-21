---
title: الترميز التلقائي
description: يرمّز سوقنا كل المخرجات افتراضياً. ما الذي يُرمَّز، وما الذي لا يُرمَّز، وكيف تنقل شيفرة من منصات Liquid الأخرى.
translated: 2026-10-18
---

<!-- NEEDS NATIVE REVIEW: translated from docs/liquid/autoescape.md -->

:::caution[أكبر فرق عن منصات Liquid الأخرى]
في سوقنا، مخرجات `{{ }}` **تُرمَّز بترميز HTML افتراضياً**، بينما تطبع منصات Liquid الأخرى القيم كما هي. اقرأ هذه الصفحة قبل نقل أي ثيم.
:::

## المعنى

```liquid
{{ customer.first_name }}
```

إن سجّل متسوّق باسم `<script>alert(1)</script>`، فإن المنصات الأخرى ستطبع شيفرة برمجية في صفحتك، أما سوقنا فيطبع `&lt;script&gt;alert(1)&lt;/script&gt;` فتظهر نصاً عادياً. تحصل على حماية من هجمات حقن الشيفرة دون أن تتذكر `| escape` في كل مكان.

## ما لا يُرمَّز

القيم التي يعرف سوقنا أنها HTML آمن تُطبع كما هي:

- **النصوص المنسّقة التي كتبها التاجر**، وتُنظَّف من الشيفرات عند حفظها: `product.description` و`page.content` و`article.content` و`collection.description`، وإعدادات `richtext` و`inline_richtext` و`html`.
- **HTML الذي تبنيه المرشحات**: `image_tag` و`stylesheet_tag` و`script_tag` و`link_to` و`time_tag` و`placeholder_svg_tag` و`payment_type_svg_tag` و`format_address` و`default_pagination` و`highlight` و`structured_data` و`newline_to_br`، ونتيجة `escape` و`json`.
- **الترجمات التي ينتهي مفتاحها بـ `_html`**، مع ترميز متغيراتها.
- **مخرجات الثيم**: `content_for_header` و`content_for_layout` والأقسام والكتل والمقتطفات.

## تعديل HTML الموثوق يحوّله إلى نص

المرشح الذي يعمل على النصوص يحوّل HTML الموثوق إلى نص، ثم يُرمَّز هذا النص:

```liquid
{{ product.description }}                                {%- comment -%} HTML {%- endcomment -%}
{{ product.description | replace: 'Soft', 'Very soft' }} {%- comment -%} مرمَّز: تظهر الوسوم نصاً {%- endcomment -%}
{{ product.description | strip_html | truncate: 120 }}  {%- comment -%} نص عادي: صحيح {%- endcomment -%}
```

لذلك: احذف HTML قبل أن تختصر النص المنسّق أو تغيّره، أو اتركه كما هو.

## لا سبيل لطباعة HTML غير موثوق

لا يوجد مرشح `raw`، والمرشح `safe` موجود للتوافق فقط، ولا يحوّل أيٌّ منهما النص إلى HTML. (الوسم [`raw`](/ar/docs/liquid/tags/raw) شيء آخر: يطبع شيفرة Liquid دون تنفيذها.) إن احتجت إلى وسوم من البيانات فابنها من أجزاء:

```liquid
<a href="{{ product.url }}" title="{{ product.title }}">{{ product.title }}</a>
```

كل قيمة تُرمَّز بما يناسب موضعها، والوسوم من كتابتك أنت.

## قائمة النقل

| شيفرة من منصات أخرى | في سوقنا |
| --- | --- |
| `{{ title \| escape }}` | تعمل (ترميز مرة واحدة). و`{{ title }}` تفعل الشيء نفسه. |
| `{{ product.description }}` | تعمل. |
| `{{ settings.text \| append: '<br>' }}` | يظهر `<br>` نصاً. ضع الوسوم خارج المخرجات: `{{ settings.text }}<br>`. |
| `{{ product.description \| truncatewords: 30 }}` | تظهر الوسوم نصاً. استخدم `{{ product.description \| strip_html \| truncatewords: 30 }}`. |
| `{{ 'x' \| t }}` وفي قيمتها HTML | أعد تسمية المفتاح لينتهي بـ `_html`. |
| `<script>var p = {{ product \| json }};</script>` | تعمل: المرشح `json` آمن داخل `<script>`. |
