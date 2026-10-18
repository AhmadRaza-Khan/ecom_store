---
title: العربية والاتجاه من اليمين لليسار
description: بناء ثيم واحد يعمل من اليسار لليمين ومن اليمين لليسار، بنصوص عربية جيدة.
translated: 2026-10-18
---

<!-- NEEDS NATIVE REVIEW: translated from docs/best-practices/rtl-arabic.md -->

الصفحات العربية تُقرأ من اليمين إلى اليسار. والثيم المبني جيداً لا يحتاج إلى ملف CSS منفصل للعربية: فالـ CSS نفسه يعمل في الاتجاهين.

## حدّد الاتجاه

```liquid
<html lang="{{ request.locale.iso_code }}" dir="{{ request.locale.direction }}">
```

قيمة `request.locale.direction` هي `rtl` للعربية (ولغات اليمين إلى اليسار الأخرى)، و`ltr` لغيرها.

## استخدم CSS المنطقي

اكتب CSS بلغة البداية والنهاية لا اليسار واليمين:

| بدلاً من | استخدم |
| --- | --- |
| `margin-left` و`margin-right` | `margin-inline-start` و`margin-inline-end` |
| `padding-left: 1rem; padding-right: 2rem` | `padding-inline: 1rem 2rem` |
| `left: 0` | `inset-inline-start: 0` |
| `text-align: left` | `text-align: start` |
| `border-left` | `border-inline-start` |
| `float: left` | `float: inline-start` |
| `border-top-left-radius` | `border-start-start-radius` |

Flexbox وgrid يتبعان الاتجاه أصلاً: `flex-direction: row` يبدأ من اليمين في العربية.

## اقلب ما يشير إلى اتجاه

الأسهم وعلامات «التالي» تشير إلى الجهة المعاكسة في العربية. اقلبها بالـ CSS لا بأيقونات مختلفة:

```css
[dir="rtl"] .icon-arrow { transform: scaleX(-1); }
```

لا تقلب الشعارات وصور المنتجات وأزرار التشغيل وعلامات الصح وأيقونات الأشياء الحقيقية.

## النصوص المختلطة

الصفحات العربية مليئة بالإنجليزية: أسماء العلامات التجارية ورموز المنتجات والبريد الإلكتروني وأرقام الهواتف. حافظ على وضوحها:

- اعزل القيم التي قد يختلف اتجاهها: `<bdi>{{ product.vendor }}</bdi>`، أو `unicode-bidi: isolate` في CSS.
- علّم الحقول التي تُكتب دائماً من اليسار لليمين: `<input type="email" dir="ltr">` وأرقام الهواتف والبطاقات.
- ضع `dir="auto"` على محتوى المستخدمين (المراجعات والأسماء) ليأخذ كل جزء اتجاهه.

## الأرقام والأسعار

تُكتب الأسعار بالأرقام الغربية في كل اللغات (`450.00 ر.ق`). اجعل أرقام الهواتف والطلبات من اليسار لليمين بالسمة `dir="ltr"` ليبقى `+974` في البداية.

## الطباعة والخطوط

- تحتاج العربية إلى ارتفاع أسطر أكبر: نحو 1.8 لنصوص المحتوى.
- لا تستخدم أبداً `letter-spacing` أو `text-transform: uppercase` مع العربية: أعدهما إلى الأصل على `[dir="rtl"]`.
- تجنّب الخط المائل في العربية، واستخدم الوزن أو اللون للتأكيد.
- استخدم خطاً عربياً بأوزان مطابقة؛ راجع [الخطوط](/ar/docs/settings/fonts).

```css
[dir="rtl"] { line-height: 1.8; }
[dir="rtl"] .heading { letter-spacing: 0; text-transform: none; }
```

## الترجمات

كل نص ظاهر يمرّ عبر [`t`](/ar/docs/liquid/filters/t) وعبر الملفين `locales/en.default.json` و`locales/ar.json`. صيغ الجمع العربية (صفر، مفرد، مثنى، قليل، كثير، وغيرها) مدعومة؛ راجع [ملفات اللغات](/ar/docs/architecture/locales).

## اختبر

عاين كل قالب بالعربية بعرض الهاتف، وابحث عن: نص ملتصق بالحافة الخطأ، وأسهم تشير إلى الخلف، وأرقام بترتيب خاطئ، وكلمات إنجليزية تكسر السطر في أماكن غريبة.
