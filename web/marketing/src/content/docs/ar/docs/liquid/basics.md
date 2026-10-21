---
title: أساسيات Liquid
description: المخرجات والوسوم والتحكم بالمسافات والعوامل والقيم الصحيحة والخاطئة والأنواع في Liquid على سوقنا.
translated: 2026-10-18
---

<!-- NEEDS NATIVE REVIEW: translated from docs/liquid/basics.md -->

Liquid لغة قوالب ثيمات سوقنا، وفيها نوعان من الوسوم: **المخرجات** بين `{{ }}` و**الوسوم** بين `{% %}`.

```liquid
{% if product.available %}
  <p>{{ product.title }} – {{ product.price | money }}</p>
{% endif %}
```

الأمثلة في هذه الصفحات تُعرض على متجر تجريبي، ومخرجاتها مُختبرة على محرك العرض، فهي ما ستحصل عليه فعلاً.

## المخرجات والمرشحات

`{{ value }}` يطبع قيمة، والمرشحات تغيّرها بالترتيب من اليسار إلى اليمين، يفصل بينها `|`:

```liquid
{{ product.title | upcase | truncate: 20 }}
{{ product.featured_image | image_url: width: 600 | image_tag: loading: 'lazy' }}
```

المخرجات [تُرمَّز تلقائياً](/ar/docs/liquid/autoescape)، وهذا أهم فرق عن منصات Liquid الأخرى.

## الوسوم

الوسوم هي المنطق: [`if`](/ar/docs/liquid/tags/if) و[`for`](/ar/docs/liquid/tags/for) و[`assign`](/ar/docs/liquid/tags/assign) و[`render`](/ar/docs/liquid/tags/render)… راجع [كل الوسوم](/ar/docs/liquid/tags).

إذا تتابعت عدة وسوم فاكتبها داخل [`liquid`](/ar/docs/liquid/tags/liquid)، وسماً في كل سطر، مع [`echo`](/ar/docs/liquid/tags/echo) للطباعة:

```liquid
{%- liquid
  assign on_sale = false
  if product.compare_at_price > product.price
    assign on_sale = true
  endif
  echo product.title
-%}
```

## التحكم بالمسافات

الشرطة `-` داخل الأقواس تحذف المسافات وفواصل الأسطر في تلك الجهة: `{%- if x -%}` و`{{- value -}}`. استخدمها في الحلقات والسمات ليبقى HTML نظيفاً.

## العوامل

| العامل | معناه |
| --- | --- |
| `==` و`!=` | يساوي، لا يساوي |
| `<` و`>` و`<=` و`>=` | المقارنات |
| `contains` | نص يحتوي نصاً آخر، أو مصفوفة تحتوي نصاً |
| `and` و`or` | الجمع بين الشروط |

:::caution[الخلط بين and وor]
يقيّم سوقنا `and` و`or` **من اليسار إلى اليمين**، فالشرط `true or false and false` خاطئ. أما منصات Liquid الأخرى فتقيّمهما من اليمين إلى اليسار فيكون صحيحاً. لا تخلط بينهما في شرط واحد: استخدم وسوم `if` متداخلة أو أسند الأجزاء إلى متغيرات أولاً.
:::

لا أقواس في الشروط، و**لا يمكن استخدام المرشحات داخل `if`**: أسند القيمة بعد ترشيحها أولاً.

```liquid
{%- assign brightness = settings.brand_color | color_brightness -%}
{%- if brightness > 128 -%}dark text{%- else -%}light text{%- endif -%}
```

## القيم الصحيحة والخاطئة

القيمتان الخاطئتان الوحيدتان هما `nil` و`false`، وكل ما عداهما صحيح، **بما في ذلك النص الفارغ و`0` والمصفوفة الفارغة**. للتحقق من «لا شيء» قارن بـ `blank` أو `empty`:

```liquid
{%- if section.settings.heading != blank -%}<h2>{{ section.settings.heading }}</h2>{%- endif -%}
{%- if collection.products == empty -%}<p>لا منتجات بعد.</p>{%- endif -%}
```

`blank` هو nil أو false أو نص فارغ أو مسافات فقط، أو مصفوفة أو كائن فارغ.

## الأنواع

| النوع | مثال |
| --- | --- |
| نص | `'Doha'` أو `"الدوحة"` |
| رقم | `4` و`4.5` (الأسعار أعداد صحيحة بأصغر وحدة: `4500` تعني 45.00) |
| منطقي | `true` و`false` |
| لا شيء | `nil` (قيمة غير معيّنة) |
| مصفوفة | `product.tags` أو `'S,M,L' \| split: ','` |
| مدى | `(1..5)` و`(1..section.settings.columns)` |

اقرأ عناصر المصفوفة بـ `[0]` أو `first` و`last`، وخصائص الكائن بـ `.name` أو `['name']`. والصيغة `settings[key]` تقرأ خاصية اسمها في متغيّر.

## التعليقات

```liquid
{% comment %}لا يُعرض.{% endcomment %}
{% # تعليق في سطر واحد %}
```

## التالي

- [الترميز التلقائي](/ar/docs/liquid/autoescape)
- [الوسوم](/ar/docs/liquid/tags) و[المرشحات](/ar/docs/liquid/filters) و[الكائنات](/ar/docs/liquid/objects)
- [الحدود](/ar/docs/liquid/limits)
