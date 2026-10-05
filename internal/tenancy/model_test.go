package tenancy

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLifecycleTransitions(t *testing.T) {
	allowed := [][2]Status{
		{StatusProvisioning, StatusTrial},
		{StatusTrial, StatusActive},
		{StatusActive, StatusPaused},
		{StatusPaused, StatusActive},
		{StatusActive, StatusFrozen},
		{StatusFrozen, StatusActive},
		{StatusActive, StatusClosed},
	}
	for _, tr := range allowed {
		assert.True(t, tr[0].CanTransitionTo(tr[1]), "%s -> %s", tr[0], tr[1])
	}
	denied := [][2]Status{
		{StatusClosed, StatusActive},
		{StatusFrozen, StatusPaused},
		{StatusActive, StatusProvisioning},
		{StatusActive, StatusActive},
		{"bogus", StatusActive},
	}
	for _, tr := range denied {
		assert.False(t, tr[0].CanTransitionTo(tr[1]), "%s -> %s", tr[0], tr[1])
	}
}

func TestModesByStatus(t *testing.T) {
	tests := []struct {
		status Status
		sf     StorefrontMode
		admin  AdminAccess
	}{
		{StatusProvisioning, StorefrontUnavailable, AdminProvisioning},
		{StatusTrial, StorefrontOpen, AdminFull},
		{StatusActive, StorefrontOpen, AdminFull},
		{StatusPaused, StorefrontOpeningSoon, AdminReadMostly},
		{StatusFrozen, StorefrontPassword, AdminBillingOnly},
		{StatusClosed, StorefrontUnavailable, AdminNone},
	}
	for _, tt := range tests {
		sc := StoreContext{Status: tt.status}
		assert.Equal(t, tt.sf, sc.StorefrontMode(), tt.status)
		assert.Equal(t, tt.admin, sc.AdminAccess(), tt.status)
	}
}
