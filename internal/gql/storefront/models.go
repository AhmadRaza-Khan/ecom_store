package storefront

import "github.com/sooquna/sooquna/internal/storefrontapi"

//go:generate go run github.com/99designs/gqlgen generate --config gqlgen.yml

// The types with arguments or relations wrap the Storefront API's own
// (storefrontapi): the same data, shaped for GraphQL by the resolvers.

type Product struct{ p storefrontapi.Product }
type ProductVariant struct {
	v       storefrontapi.Variant
	options []string // the product's option names
}
type Image struct{ i storefrontapi.Image }
type Collection struct{ c storefrontapi.Collection }
type Page struct{ p storefrontapi.Page }
type Cart struct{ c storefrontapi.Cart }
type CartLine struct {
	l storefrontapi.CartLine
}
type Customer struct {
	token string
	p     map[string]any
}

func (Product) IsNode()                {}
func (p Product) GetID() string        { return gid("Product", p.p.ID.String()) }
func (ProductVariant) IsNode()         {}
func (v ProductVariant) GetID() string { return gid("ProductVariant", v.v.ID.String()) }
func (Collection) IsNode()             {}
func (c Collection) GetID() string     { return gid("Collection", c.c.ID.String()) }
func (Page) IsNode()                   {}
func (p Page) GetID() string           { return gid("Page", p.p.ID.String()) }
func (Cart) IsNode()                   {}
func (c Cart) GetID() string           { return gid("Cart", c.c.Token) }
func (CartLine) IsNode()               {}
func (l CartLine) GetID() string       { return gid("CartLine", l.l.Key) }

func gid(kind, id string) string { return "gid://sooquna/" + kind + "/" + id }
