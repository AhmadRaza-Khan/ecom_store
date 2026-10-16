package render

import (
	"sort"
	"strings"
	"sync"
)

// The Liquid reference the code editor uses for autocomplete and hover
// docs (specs 19 §1), and later the theme docs (33). Filters registered in
// addFilters must be listed here (TestLiquidSpecCoversFilters).

var registeredFilters sync.Map // name → true; filled by addFilters

type SpecItem struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Syntax  string `json:"syntax,omitempty"`
}

type SpecObject struct {
	Name       string     `json:"name"`
	Summary    string     `json:"summary"`
	Properties []SpecItem `json:"properties,omitempty"`
}

type LiquidSpecDoc struct {
	Tags    []SpecItem   `json:"tags"`
	Filters []SpecItem   `json:"filters"`
	Objects []SpecObject `json:"objects"`
}

func items(src string) []SpecItem {
	lines := strings.Split(strings.TrimSpace(src), "\n")
	out := make([]SpecItem, 0, len(lines))
	for _, l := range lines {
		parts := strings.SplitN(strings.TrimSpace(l), " | ", 3)
		it := SpecItem{Name: parts[0]}
		if len(parts) > 1 {
			it.Summary = parts[1]
		}
		if len(parts) > 2 {
			it.Syntax = parts[2]
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

var specTags = items(`
assign | Creates a variable. | {% assign name = value %}
capture | Captures the rendered content into a variable. | {% capture name %}…{% endcapture %}
case | Switch on a value with when / else. | {% case value %}{% when a %}…{% else %}…{% endcase %}
comment | Text that isn't rendered. | {% comment %}…{% endcomment %}
cycle | Loops through a group of strings, one per call. | {% cycle 'odd', 'even' %}
decrement | Decreases a counter variable. | {% decrement name %}
echo | Outputs an expression (inside liquid tags). | {% echo value %}
for | Repeats a block for each item. | {% for item in array limit: 4 offset: 0 %}…{% else %}…{% endfor %}
break | Stops a for loop. | {% break %}
continue | Skips to the next loop iteration. | {% continue %}
if | Renders a block when a condition is true. | {% if condition %}…{% elsif other %}…{% else %}…{% endif %}
unless | Renders a block when a condition is false. | {% unless condition %}…{% endunless %}
increment | Increases a counter variable. | {% increment name %}
liquid | Several tags in one block, one per line. | {% liquid … %}
raw | Outputs Liquid code without rendering it. | {% raw %}…{% endraw %}
tablerow | Generates table rows. | {% tablerow item in array cols: 3 %}…{% endtablerow %}
render | Renders a snippet with its own variables. | {% render 'snippet', product: product %}
section | Renders a section statically. | {% section 'name' %}
sections | Renders a section group (header, footer). | {% sections 'header-group' %}
content_for | Renders theme blocks of a section ('blocks') or a static block. | {% content_for 'blocks' %}
layout | Picks the layout for a template (none to render without one). | {% layout 'theme' %}
form | Renders an HTML form for a storefront action. | {% form 'product', product %}…{% endform %}
paginate | Splits an array into pages. | {% paginate collection.products by 24 %}…{% endpaginate %}
schema | Settings, blocks and presets of a section or block (JSON). | {% schema %}{ "name": "…" }{% endschema %}
style | CSS that updates live with settings in the editor. | {% style %}…{% endstyle %}
stylesheet | CSS for a section, bundled by the theme. | {% stylesheet %}…{% endstylesheet %}
javascript | JS for a section, bundled by the theme. | {% javascript %}…{% endjavascript %}
`)

var specFilters = items(`
abs | Absolute value of a number.
append | Adds a string to the end. | 'a' | append: 'b'
at_least | Limits a number to a minimum. | 4 | at_least: 5
at_most | Limits a number to a maximum. | 6 | at_most: 5
capitalize | Upper-cases the first character.
ceil | Rounds up.
compact | Removes nil items from an array.
concat | Joins two arrays. | a | concat: b
date | Formats a date. | article.published_at | date: '%d %b %Y'
default | A fallback for empty values. | value | default: 'x'
divided_by | Divides a number. | 10 | divided_by: 2
downcase | Lower-cases a string.
escape | Escapes HTML.
escape_once | Escapes HTML without double-escaping.
first | First item of an array.
floor | Rounds down.
join | Joins array items with a separator. | tags | join: ', '
json | Outputs a value as JSON.
md5 | MD5 hash of a string (hex). | 'text'
sha1 | SHA-1 hash of a string (hex). | 'text'
sha256 | SHA-256 hash of a string (hex). | 'text'
last | Last item of an array.
lstrip | Removes leading whitespace.
map | Takes one property from every item. | products | map: 'title'
minus | Subtracts a number.
modulo | Remainder of a division.
newline_to_br | Turns line breaks into <br>.
plus | Adds a number.
prepend | Adds a string to the start.
remove | Removes every occurrence of a string.
remove_first | Removes the first occurrence of a string.
replace | Replaces every occurrence of a string. | s | replace: 'a', 'b'
replace_first | Replaces the first occurrence of a string.
reverse | Reverses an array.
round | Rounds to a number of decimals. | 4.56 | round: 1
rstrip | Removes trailing whitespace.
size | Number of characters or items.
slice | Part of a string or array. | s | slice: 0, 5
sort | Sorts an array (case-sensitive). | products | sort: 'price'
sort_natural | Sorts an array (case-insensitive).
split | Splits a string into an array. | s | split: ','
strip | Removes surrounding whitespace.
strip_html | Removes HTML tags.
strip_newlines | Removes line breaks.
times | Multiplies a number.
truncate | Shortens a string to a length. | s | truncate: 20
truncatewords | Shortens a string to a number of words.
uniq | Removes duplicates from an array.
upcase | Upper-cases a string.
url_decode | Decodes a URL-encoded string.
url_encode | URL-encodes a string.
where | Items whose property matches a value. | products | where: 'available', true
t | Translation from the theme's locale files. | 'cart.title' | t
money | Price in the store currency. | product.price | money
money_with_currency | Price with the currency code.
money_without_trailing_zeros | Price without .00.
money_without_currency | Price as a plain number.
asset_url | URL of a file in assets/. | 'theme.css' | asset_url
asset_img_url | Image URL of a file in assets/.
global_asset_url | URL of a platform-wide asset.
shopify_asset_url | Platform asset URL (compatibility alias).
file_url | URL of a file from Content > Files. | 'size-guide.pdf' | file_url
file_img_url | Image URL of a file from Content > Files.
image_url | Image URL at a size. | product.featured_image | image_url: width: 800
img_url | Image URL at a size (older form). | image | img_url: '600x'
product_img_url | Product image URL (older form).
image_tag | <img> tag with srcset, width and height. | image | image_url: width: 800 | image_tag
img_tag | Simple <img> tag (older form).
stylesheet_tag | <link rel="stylesheet"> for a URL. | 'base.css' | asset_url | stylesheet_tag
script_tag | <script> tag for a URL.
preload_tag | <link rel="preload"> for an asset.
link_to | <a> tag. | 'Shop' | link_to: '/collections/all'
within | Collection-aware product URL. | product.url | within: collection
url_for_type | URL of a product type collection.
url_for_vendor | URL of a vendor collection.
link_to_type | Link to a product type collection.
link_to_vendor | Link to a vendor collection.
url_param_escape | Escapes a string for a URL parameter.
url_escape | Escapes a string for a URL.
sort_by | Collection URL with a sort order. | collection.url | sort_by: 'price-ascending'
handle | Turns a string into a handle.
handleize | Turns a string into a handle (alias).
placeholder_svg_tag | A placeholder illustration. | 'product-1' | placeholder_svg_tag
time_tag | <time> tag for a date.
highlight | Wraps search terms in <strong>. | item.title | highlight: search.terms
weight_with_unit | Weight with the store unit.
format_address | An address as HTML lines.
payment_type_svg_tag | Payment method icon.
structured_data | JSON-LD for a product or article.
color_to_rgb | Colour as rgb().
color_brightness | Perceived brightness of a colour (0–255).
color_modify | Changes red/green/blue/alpha/hue/saturation/lightness. | color | color_modify: 'alpha', 0.5
color_mix | Mixes two colours. | a | color_mix: b, 50
color_lighten | Lightens a colour. | color | color_lighten: 20
color_darken | Darkens a colour.
font_face | @font-face rule for a font setting.
font_url | URL of a font file.
font_modify | A font setting at another weight or style. | font | font_modify: 'weight', 'bold'
pluralize | Singular or plural form. | count | pluralize: 'item', 'items'
default_pagination | Pagination links for paginate.
`)

func props(src string) []SpecItem { return items(src) }

var specObjects = func() []SpecObject {
	o := []SpecObject{
		{Name: "shop", Summary: "The store.", Properties: props(`
name | Store name.
email | Contact email.
phone | Support phone.
url | Storefront URL.
domain | Primary domain.
currency | Store currency code.
money_format | Money format.
description | Home page description.
policies | Store policies.
privacy_policy | Privacy policy.
refund_policy | Refund policy.
shipping_policy | Shipping policy.
terms_of_service | Terms of service.
products_count | Number of products.
collections_count | Number of collections.
types | Product types.
vendors | Vendors.
enabled_payment_types | Payment methods shown at checkout.`)},
		{Name: "product", Summary: "A product (product pages, loops).", Properties: props(`
id | ID.
title | Title.
handle | Handle.
url | URL.
description | Description (HTML).
vendor | Vendor.
type | Product type.
tags | Tags.
price | Lowest variant price.
price_min | Lowest price.
price_max | Highest price.
price_varies | True when variants differ in price.
compare_at_price | Compare-at price.
available | In stock.
featured_image | First image.
featured_media | First media.
images | Images.
media | Media.
options | Option names.
options_with_values | Options with their values.
variants | Variants.
selected_variant | Variant from ?variant=.
selected_or_first_available_variant | Selected or first available variant.
first_available_variant | First available variant.
has_only_default_variant | True without options.
collections | Collections it's in.
metafields | Custom fields.
published_at | Publish date.
created_at | Created date.
template_suffix | Alternate template.
rating | Average published review rating, 1 decimal (store feature "reviews"; nil without reviews).
rating_count | Published reviews.
reviews | Reviews: summary {average, count, histogram}, items, page, pages, sort (?reviews_page, ?reviews_sort).
bestseller | True for the store's top sellers (store feature "product_badges").`)},
		{Name: "variant", Summary: "A product variant.", Properties: props(`
id | ID.
title | Title.
sku | SKU.
barcode | Barcode.
price | Price.
compare_at_price | Compare-at price.
available | In stock.
inventory_quantity | Stock at sale locations.
inventory_policy | continue or deny when sold out.
option1 | First option value.
option2 | Second option value.
option3 | Third option value.
options | Option values.
featured_image | Image.
weight | Weight.
weight_unit | Weight unit.
requires_shipping | Needs shipping.
url | URL with ?variant=.
product | The product.`)},
		{Name: "collection", Summary: "A collection (collection pages).", Properties: props(`
id | ID.
title | Title.
handle | Handle.
url | URL.
description | Description (HTML).
image | Image.
products | Products on this page.
products_count | Products in the collection.
all_products_count | All products, before filters.
filters | Storefront filters.
sort_by | Current sort order.
sort_options | Available sort orders.
default_sort_by | Default sort order.
current_type | Type when browsing /collections/types.
current_vendor | Vendor when browsing /collections/vendors.
template_suffix | Alternate template.`)},
		{Name: "collections", Summary: "All collections, by handle (collections['sale'])."},
		{Name: "all_products", Summary: "Products by handle (all_products['shirt']), up to 20 per page."},
		{Name: "cart", Summary: "The shopper's cart.", Properties: props(`
item_count | Number of items.
items | Line items.
total_price | Total.
original_total_price | Total before discounts.
total_discount | Discounts.
total_weight | Weight.
note | Order note.
attributes | Cart attributes.
currency | Currency.
requires_shipping | Has items that ship.
discount_applications | Discounts applied.
empty? | True when empty.`)},
		{Name: "line_item", Summary: "A cart line (cart.items).", Properties: props(`
id | Line key.
key | Line key.
title | Product and variant title.
quantity | Quantity.
price | Unit price.
final_price | Unit price after discounts.
line_price | Line total.
final_line_price | Line total after discounts.
product | Product.
variant | Variant.
image | Image.
url | Variant URL.
properties | Line properties.
url_to_remove | URL that removes the line.`)},
		{Name: "customer", Summary: "The signed-in customer (nil for guests).", Properties: props(`
id | ID.
name | Full name.
first_name | First name.
last_name | Last name.
email | Email.
phone | Phone.
orders | Orders.
orders_count | Number of orders.
addresses | Addresses.
default_address | Default address.
accepts_marketing | Subscribed to email.
tags | Tags.`)},
		{Name: "page", Summary: "A content page.", Properties: props(`
id | ID.
title | Title.
handle | Handle.
url | URL.
content | Content (HTML).
author | Author.
published_at | Publish date.
template_suffix | Alternate template.`)},
		{Name: "blog", Summary: "A blog.", Properties: props(`
id | ID.
title | Title.
handle | Handle.
url | URL.
articles | Articles on this page.
articles_count | Number of articles.
all_tags | Tags used by its articles.
comments_enabled? | Comments allowed.`)},
		{Name: "article", Summary: "A blog post.", Properties: props(`
id | ID.
title | Title.
handle | Handle.
url | URL.
content | Content (HTML).
excerpt | Summary (HTML).
excerpt_or_content | Summary, else content.
author | Author.
image | Image.
tags | Tags.
published_at | Publish date.
comments | Published comments.
comments_count | Number of comments.
comment_post_url | Comment form URL.`)},
		{Name: "linklists", Summary: "Navigation menus by handle (linklists['main-menu'].links)."},
		{Name: "link", Summary: "A menu link.", Properties: props(`
title | Title.
url | URL.
active | Current page.
child_active | A child is the current page.
links | Child links.
type | Link type.
object | Linked resource.`)},
		{Name: "request", Summary: "The current request.", Properties: props(`
host | Host name.
path | Path.
locale | Current language.
page_type | Template type (product, collection…).
design_mode | True in the theme editor.
visual_preview_mode | True in a preview.`)},
		{Name: "routes", Summary: "Storefront URLs (localized).", Properties: props(`
root_url | Home.
cart_url | Cart.
cart_add_url | Add to cart.
cart_change_url | Change cart.
cart_update_url | Update cart.
account_url | Account.
account_login_url | Sign in.
account_logout_url | Sign out.
account_register_url | Create account.
collections_url | All collections.
all_products_collection_url | All products.
search_url | Search.
predictive_search_url | Predictive search.`)},
		{Name: "localization", Summary: "Languages and countries.", Properties: props(`
language | Current language.
available_languages | Languages.
country | Current country.
available_countries | Countries.`)},
		{Name: "search", Summary: "Search results (search template).", Properties: props(`
performed | A search ran.
terms | Query.
results | Results.
results_count | Number of results.
filters | Filters.
sort_by | Sort order.
types | Resource types searched.`)},
		{Name: "settings", Summary: "Theme settings (config/settings_schema.json)."},
		{Name: "features", Summary: "Store features that are on: features.wishlist, features.reviews… (Features in admin). Sections, blocks and settings groups with \"capability\" in their schema render only while theirs is on.", Properties: props(`
wishlist | Wishlist.
reviews | Product reviews.
back_in_stock | Back-in-stock alerts.
back_in_stock_whatsapp | Back-in-stock alerts can go to WhatsApp.
quick_view | Quick view.
image_zoom | Image zoom.
product_badges | Product badges.
stock_status | Stock status.
order_tracking | Order lookup (/orders/lookup).`)},
		{Name: "wishlist", Summary: "The wishlist page (/wishlist).", Properties: props(`
products | Saved products.
count | How many.
signed_in | The list is the customer's account list.
api_url | JSON endpoint for the list.`)},
		{Name: "recently_viewed", Summary: "Products the shopper viewed (from ?recent_ids=, sent by the recently-viewed section).", Properties: props(`
products | Products.
size | How many.`)},
		{Name: "section", Summary: "The current section.", Properties: props(`
id | Section ID.
settings | Section settings (schema).
blocks | Blocks.
index | Position on the page (1-based).
location | Section group or template.`)},
		{Name: "block", Summary: "The current block.", Properties: props(`
id | Block ID.
type | Block type.
settings | Block settings (schema).
shopify_attributes | Attributes the theme editor needs (output on the block's wrapper).`)},
		{Name: "template", Summary: "The current template.", Properties: props(`
name | Type (product, collection…).
suffix | Alternate template suffix.
directory | Folder (customers…).`)},
		{Name: "forloop", Summary: "Loop state inside for.", Properties: props(`
index | 1-based index.
index0 | 0-based index.
first | First iteration.
last | Last iteration.
length | Number of iterations.
rindex | Index from the end.`)},
		{Name: "paginate", Summary: "Pagination state inside paginate.", Properties: props(`
current_page | Current page.
pages | Number of pages.
items | Number of items.
page_size | Items per page.
next | Next page link.
previous | Previous page link.
parts | Page links.`)},
		{Name: "form", Summary: "Form state inside form.", Properties: props(`
posted_successfully? | Submitted without errors.
errors | Errors.
email | Submitted email.
body | Submitted message.`)},
		{Name: "image", Summary: "An image.", Properties: props(`
src | Image URL.
alt | Alt text.
width | Width.
height | Height.
aspect_ratio | Width ÷ height.
focal_point | Focal point.`)},
		{Name: "content_for_header", Summary: "Required in layout <head>: scripts and meta the platform adds."},
		{Name: "content_for_layout", Summary: "Required in layout <body>: the template's content."},
		{Name: "page_title", Summary: "SEO title of the current page."},
		{Name: "page_description", Summary: "SEO description of the current page."},
		{Name: "canonical_url", Summary: "Canonical URL of the current page."},
	}
	sort.Slice(o, func(i, j int) bool { return o[i].Name < o[j].Name })
	return o
}()

// LiquidSpec is the editor's Liquid reference.
func LiquidSpec() LiquidSpecDoc {
	return LiquidSpecDoc{Tags: specTags, Filters: specFilters, Objects: specObjects}
}
