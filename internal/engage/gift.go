package engage

import (
	"context"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// Gift messages (store feature "gift_message"): written at checkout, kept
// on the order for the packer, shown back to the buyer.

// GiftMessages tells checkout whether the store takes them, and how long.
func (s *Service) GiftMessages(ctx context.Context, tx db.TenantTx) (bool, int) {
	set := s.set(ctx, tx)
	if !set.On(features.GiftMessage) {
		return false, 0
	}
	return true, int(set.Int(features.GiftMessage, "max_length"))
}

func (s *Service) giftPanel(_ context.Context, _ db.TenantTx, _ features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	if !o.Gift || o.GiftMessage == "" {
		return nil
	}
	return &account.Panel{Key: "gift", Title: t(v.Lang, "gift.title"), Body: renderHTML("gift_panel.html", view{Lang: v.Lang, Data: o.GiftMessage}), Order: 60}
}
