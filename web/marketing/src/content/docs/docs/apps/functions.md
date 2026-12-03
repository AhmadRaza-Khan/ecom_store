---
title: Functions
description: Change a store's checkout with WebAssembly — discounts, cart changes, delivery and payment options, checkout rules and where orders ship from. The targets, the input query, the answers, the limits and how failures are handled.
updated: 2026-12-03
---

A function is a small WebAssembly program an app ships that Sooquna runs inside checkout. It reads the cart and answers with what to change: a discount, a hidden payment method, a rule the cart breaks. It runs on Sooquna's servers, next to the store's data, so it adds no network request and works for every buyer.

## The files

Each function is a folder in the app's version:

```text
extensions/
  functions/
    vip-discount/
      function.wasm     the compiled module
      function.json     what it is and its settings
      input.graphql     what it reads
```

`function.json`:

```json
{
  "name": "VIP discount",
  "target": "cart.discounts",
  "description": "Takes a percentage off orders of customers tagged VIP.",
  "default_on": false,
  "settings": [
    { "type": "number", "id": "percent", "label": "Percentage off", "default": 10 }
  ]
}
```

| Field | |
|---|---|
| `target` | where it runs (see below) |
| `name`, `description` | what the merchant sees under **Apps › Installed apps › Checkout functions** |
| `settings` | settings the merchant fills in, in the same format as [block settings](/docs/architecture/blocks). The function reads them as `settings` |
| `default_on` | on as soon as the store installs the app. Otherwise the merchant turns it on |
| `on_error` | `"skip"` (the default) or, for `cart.validation` only, `"block"`: see [When a function fails](#when-a-function-fails) |

A version has at most 10 functions.

## Targets

| Target | Runs | It can |
|---|---|---|
| `cart.transform` | when the cart is priced, first | expand a line into a bundle of items, change a line's title or price |
| `cart.discounts` | when the cart is priced | offer discounts off lines, the order or shipping |
| `delivery.customization` | after shipping rates are found | hide, rename or reorder delivery options |
| `payment.customization` | after payment methods are listed | hide, rename or reorder payment methods |
| `cart.validation` | after the checkout is priced | stop the buyer from paying, with a message |
| `fulfillment.constraints` | when stock is reserved for an online order | choose which locations a line may ship from |

Cart transforms and discounts run in the cart too, so prices don't change between the cart and checkout.

## The module

A function is a WASI command (preview 1): it reads its input as JSON on **stdin** and writes its answer as JSON to **stdout**. Anything written to **stderr** is kept, up to 4 KB, as the run's logs when it fails. Build it with any language that targets `wasm32-wasip1`: Rust, TinyGo, C, or JavaScript with Javy.

```rust
use std::io::{self, Read};
use serde_json::{json, Value};

fn main() {
    let mut raw = String::new();
    io::stdin().read_to_string(&mut raw).unwrap();
    let input: Value = serde_json::from_str(&raw).unwrap();

    let vip = input["cart"]["buyer"]["customer"]["tags"]
        .as_array().map_or(false, |t| t.iter().any(|x| x == "VIP"));
    let percent = input["settings"]["percent"].as_f64().unwrap_or(10.0);

    let discounts = if vip {
        json!([{ "title": "VIP", "value": { "percentage": percent }, "targets": [{ "order": {} }] }])
    } else {
        json!([])
    };
    println!("{}", json!({ "discounts": discounts }));
}
```

A function has no files, network, environment or clock, and its random numbers are fixed: it gives the same answer for the same input.

## The input query

`input.graphql` selects what the function reads, and its input has exactly that shape. Ask only for what you use: a small input is faster.

```graphql
query Input {
  cart {
    lines {
      id
      quantity
      cost { subtotal }
      merchandise { id product { handle vip: metafield(namespace: "custom", key: "vip") { value } } }
    }
    buyer { customer { tags number_of_orders } }
  }
  settings
}
```

- Fields can be renamed with an alias (`vip: metafield(…)`).
- `metafield(namespace: "…", key: "…")` reads a metafield of the shop, a product or the customer, with `value` (as JSON) and `type`. A missing metafield is `null`.
- The query is checked when you upload the version: a field the target can't read fails the **Functions** check.

**Amounts are integers in minor units** of the store's currency: `1250` is 12.50.

### What every target can read

| Field | |
|---|---|
| `shop { handle currency country_code metafield }` | the store |
| `settings` | the function's settings as the merchant set them |
| `locale` | the buyer's language |

### The cart (all targets except `fulfillment.constraints`)

```text
cart {
  lines {
    id                     the line's ID (answers refer to it)
    quantity
    properties             the line's properties, an object
    cost { unit_price compare_at_price subtotal total }
    merchandise {
      id sku title requires_shipping weight_grams
      product { id handle title vendor product_type tags is_gift_card collection_ids metafield }
    }
    components { quantity merchandise { … } }      a bundle's items
  }
  item_count currency discount_codes note
  cost { subtotal total }
  buyer {
    email phone
    customer { id email phone first_name last_name tags number_of_orders amount_spent accepts_marketing metafield }
  }
  delivery_address { country_code province_code city zip }
}
```

`customer` is `null` when the buyer isn't signed in. `delivery_address` is `null` until they enter one.

`delivery.customization` can also read `delivery_options { handle kind title price }`, and `payment.customization` can read `payment_methods { handle kind title }`.

### Fulfillment constraints

```text
fulfillment {
  lines { id quantity merchandise { … } locations { id name country_code city available } }
  delivery_address { country_code province_code city zip }
}
locations { id name country_code city }
```

Lines are numbered `"0"`, `"1"`… Each lists the store's locations that fulfil online orders, with what's `available` there.

## Answers

An answer with fields Sooquna doesn't know, or values out of range, is refused like a failed run.

### cart.discounts

```json
{
  "discounts": [
    {
      "title": "VIP 10%",
      "value": { "percentage": 10 },
      "targets": [{ "order": {} }],
      "combines_with": { "product": true, "order": false, "shipping": true }
    },
    {
      "title": "Second shirt 25 off",
      "value": { "fixed_amount": 2500, "applies_once_per_order": true },
      "targets": [{ "line": "1f7c…" }, { "variant": "6a0e…" }]
    }
  ]
}
```

- `value`: `percentage` (above 0, up to 100) or `fixed_amount` (minor units; off each item unless `applies_once_per_order`).
- `targets`: lines (by `line` ID or `variant` ID), `{ "order": {} }`, or `{ "shipping": {} }`. Not a mix.
- The discounts compete with the store's own and with each other, and combine by `combines_with`, like any [discount](/help/marketing/discounts). The buyer sees the title.

### cart.transform

```json
{
  "operations": [
    { "expand": { "line": "1f7c…", "title": "Gift box", "items": [{ "variant": "6a0e…", "quantity": 2 }], "price": { "fixed_unit_price": 9900 } } },
    { "update": { "line": "8b21…", "title": "Linen shirt, member price", "price": { "fixed_unit_price": 4000 } } }
  ]
}
```

- `expand` turns a line into a bundle: its items hold the stock and are shipped and taxed, the line is what the buyer pays for. If an item can't be sold, the line stays as it was. A line that is already a bundle isn't expanded again.
- `update` changes a line's title or unit price.

### delivery.customization and payment.customization

```json
{
  "operations": [
    { "hide": { "handle": "cod" } },
    { "rename": { "handle": "standard-a1b2", "title": "Standard (2–3 days)" } },
    { "move": { "handle": "card", "index": 0 } }
  ]
}
```

Hiding the delivery option or payment method the buyer chose makes them choose again.

### cart.validation

```json
{ "errors": [{ "message": "Only 2 of this item per order.", "target": "1f7c…" }] }
```

`target` is a line's ID or `"cart"`. While any function returns errors, the buyer sees the messages above **Pay now** and can't pay. Write messages for buyers, in the store's language (`locale`).

### fulfillment.constraints

```json
{ "constraints": [{ "lines": ["0"], "locations": ["9c4d…"] }] }
```

Each line listed may only ship from those locations. When several constraints name the same line, it ships from a location they all allow. A constraint that leaves no location that fulfils online orders is ignored.

## Limits

| | |
|---|---|
| Module | 2 MB |
| Memory | 16 MB |
| Input | 128 KB |
| Answer | 64 KB |
| Run time | aim for under **5 ms**; a run is cut off at 50 ms |
| Operations, discounts or errors in an answer | 100 |
| Functions run at one target | 25 |

## When a function fails

A run fails when the module traps or exits with an error, runs out of time, writes nothing, or answers in a way Sooquna can't use. Checkout then carries on **without that function**: an infinite loop can't stop a store from selling. A `cart.validation` function with `"on_error": "block"` stops payment instead, with a message that the order can't be checked right now. Use it only when letting an order through unchecked is worse than losing it.

Failed runs, and runs slower than 5 ms, are listed in the partner dashboard under **Connected apps › Versions › Function errors** for 30 days: the store, version, time taken, the error and what the function wrote to stderr. The input isn't kept, because it holds buyers' data.

## Checks on upload

Every function is checked when its version is uploaded. The version is refused if a function has missing files, an unknown target, a query that asks for fields the target can't read, a module that isn't a WASI command or imports anything but WASI, or if it runs out of time on a sample cart. Answers that don't fit the target on the sample cart, and runs over 5 ms, are warnings.
