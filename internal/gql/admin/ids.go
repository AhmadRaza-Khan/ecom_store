package admin

import (
	"github.com/sooquna/sooquna/internal/gql"
)

// Node methods of the hand-written types (global ids: gql.GID).

func (Product) IsNode()                {}
func (p Product) GetID() string        { return gql.GID("Product", p.UUID) }
func (ProductVariant) IsNode()         {}
func (v ProductVariant) GetID() string { return gql.GID("ProductVariant", v.UUID) }
func (InventoryItem) IsNode()          {}
func (i InventoryItem) GetID() string  { return gql.GID("InventoryItem", i.UUID) }
func (InventoryLevel) IsNode()         {}
func (l InventoryLevel) GetID() string {
	return gql.GIDString("InventoryLevel", l.itemID.String()+"?location_id="+l.locationID.String())
}
func (Collection) IsNode()         {}
func (c Collection) GetID() string { return gql.GID("Collection", c.UUID) }
func (Customer) IsNode()           {}
func (c Customer) GetID() string   { return gql.GID("Customer", c.UUID) }
func (Order) IsNode()              {}
func (o Order) GetID() string      { return gql.GID("Order", o.UUID) }
func (LineItem) IsNode()           {}
func (l LineItem) GetID() string   { return gql.GID("LineItem", l.UUID) }
