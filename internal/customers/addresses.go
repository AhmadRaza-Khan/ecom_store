package customers

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/platform/address"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
)

const maxAddresses = 50

var ErrAddressNotFound = errs.NotFound("address_not_found", "Address not found.")

type AddressInput struct {
	address.Address
	Default bool `json:"default"`
}

func addressErr(fe []address.FieldError) error {
	out := make([]errs.FieldError, len(fe))
	for i, f := range fe {
		out[i] = errs.FieldError{Field: f.Field, Code: f.Code, Message: f.Message}
	}
	return errs.Invalid("invalid_address", out[0].Message, out...)
}

func (s *Service) checkAddress(ctx context.Context, in *AddressInput) error {
	if in.CountryCode == "" {
		in.CountryCode = current(ctx).Country
	}
	in.Normalize()
	if fe := in.Validate(); len(fe) > 0 {
		return addressErr(fe)
	}
	return nil
}

func (s *Service) addAddress(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, customerID uuid.UUID, in AddressInput) (customersdb.CustomerAddress, error) {
	if err := s.checkAddress(ctx, &in); err != nil {
		return customersdb.CustomerAddress{}, err
	}
	n, err := q.CountAddresses(ctx, customerID)
	if err != nil {
		return customersdb.CustomerAddress{}, err
	}
	if n >= maxAddresses {
		return customersdb.CustomerAddress{}, errs.Invalid("too_many_addresses", "A customer can have at most 50 addresses.")
	}
	makeDefault := in.Default || n == 0
	if makeDefault {
		if err := q.ClearDefaultAddress(ctx, customerID); err != nil {
			return customersdb.CustomerAddress{}, err
		}
	}
	extra, _ := json.Marshal(in.Extra)
	return q.InsertAddress(ctx, customersdb.InsertAddressParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: customerID,
		FirstName: in.FirstName, LastName: in.LastName, Company: in.Company, Address1: in.Address1, Address2: in.Address2, City: in.City,
		ProvinceCode: in.ProvinceCode, Zip: in.Zip, CountryCode: in.CountryCode, Phone: in.Phone, Extra: extra,
		Latitude: floatNumeric(in.Latitude), Longitude: floatNumeric(in.Longitude), IsDefault: makeDefault})
}

// addressAccess: addresses are PII (specs 10 §5).
func addressAccess(ctx context.Context) error {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return err
	}
	if !authz.CanSeePII(ctx) {
		return ErrPIIRequired
	}
	return nil
}

// AddAddress adds an address; the first one becomes the default.
func (s *Service) AddAddress(ctx context.Context, customerID uuid.UUID, in AddressInput) (Address, error) {
	if err := addressAccess(ctx); err != nil {
		return Address{}, err
	}
	var out Address
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := mustGet(ctx, q, customerID); err != nil {
			return err
		}
		a, err := s.addAddress(ctx, tx, q, customerID, in)
		if err != nil {
			return err
		}
		out = addressView(a, true)
		return s.addressChanged(ctx, tx, customerID, a.ID, "address.added")
	})
	return out, err
}

func (s *Service) addressChanged(ctx context.Context, tx db.TenantTx, customerID, addressID uuid.UUID, verb string) error {
	if err := s.record(ctx, tx, customerID, verb, nil); err != nil {
		return err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "customer." + verb, ResourceType: resourceCustomer, ResourceID: customerID.String(),
		Metadata: map[string]any{"address_id": addressID.String()}}); err != nil {
		return err
	}
	return s.emit(ctx, tx, "customer.updated", customerID, nil)
}

// UpdateAddress replaces an address; Default promotes it.
func (s *Service) UpdateAddress(ctx context.Context, customerID, addressID uuid.UUID, in AddressInput) (Address, error) {
	if err := addressAccess(ctx); err != nil {
		return Address{}, err
	}
	var out Address
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		a, err := s.updateAddress(ctx, q, customerID, addressID, in)
		if err != nil {
			return err
		}
		out = addressView(a, true)
		return s.addressChanged(ctx, tx, customerID, addressID, "address.updated")
	})
	return out, err
}

func (s *Service) updateAddress(ctx context.Context, q *customersdb.Queries, customerID, addressID uuid.UUID, in AddressInput) (customersdb.CustomerAddress, error) {
	if _, err := mustGet(ctx, q, customerID); err != nil {
		return customersdb.CustomerAddress{}, err
	}
	if _, err := q.GetAddress(ctx, customersdb.GetAddressParams{CustomerID: customerID, ID: addressID}); errors.Is(err, pgx.ErrNoRows) {
		return customersdb.CustomerAddress{}, ErrAddressNotFound
	}
	if err := s.checkAddress(ctx, &in); err != nil {
		return customersdb.CustomerAddress{}, err
	}
	extra, _ := json.Marshal(in.Extra)
	a, err := q.UpdateAddress(ctx, customersdb.UpdateAddressParams{CustomerID: customerID, ID: addressID,
		FirstName: in.FirstName, LastName: in.LastName, Company: in.Company, Address1: in.Address1, Address2: in.Address2, City: in.City,
		ProvinceCode: in.ProvinceCode, Zip: in.Zip, CountryCode: in.CountryCode, Phone: in.Phone, Extra: extra,
		Latitude: floatNumeric(in.Latitude), Longitude: floatNumeric(in.Longitude)})
	if err != nil {
		return a, err
	}
	if in.Default && !a.IsDefault {
		if err := setDefault(ctx, q, customerID, addressID); err != nil {
			return a, err
		}
		a.IsDefault = true
	}
	return a, nil
}

func setDefault(ctx context.Context, q *customersdb.Queries, customerID, addressID uuid.UUID) error {
	if err := q.ClearDefaultAddress(ctx, customerID); err != nil {
		return err
	}
	return q.SetDefaultAddress(ctx, customersdb.SetDefaultAddressParams{CustomerID: customerID, ID: addressID})
}

// SetDefaultAddress makes an address the default.
func (s *Service) SetDefaultAddress(ctx context.Context, customerID, addressID uuid.UUID) error {
	if err := addressAccess(ctx); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := mustGet(ctx, q, customerID); err != nil {
			return err
		}
		if _, err := q.GetAddress(ctx, customersdb.GetAddressParams{CustomerID: customerID, ID: addressID}); errors.Is(err, pgx.ErrNoRows) {
			return ErrAddressNotFound
		}
		if err := setDefault(ctx, q, customerID, addressID); err != nil {
			return err
		}
		return s.addressChanged(ctx, tx, customerID, addressID, "address.default_changed")
	})
}

// DeleteAddress removes an address; the oldest remaining becomes default.
func (s *Service) DeleteAddress(ctx context.Context, customerID, addressID uuid.UUID) error {
	if err := addressAccess(ctx); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := mustGet(ctx, q, customerID); err != nil {
			return err
		}
		if err := deleteAddress(ctx, q, customerID, addressID); err != nil {
			return err
		}
		return s.addressChanged(ctx, tx, customerID, addressID, "address.deleted")
	})
}

func deleteAddress(ctx context.Context, q *customersdb.Queries, customerID, addressID uuid.UUID) error {
	a, err := q.GetAddress(ctx, customersdb.GetAddressParams{CustomerID: customerID, ID: addressID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAddressNotFound
	}
	if err != nil {
		return err
	}
	if _, err := q.DeleteAddress(ctx, customersdb.DeleteAddressParams{CustomerID: customerID, ID: addressID}); err != nil {
		return err
	}
	if !a.IsDefault {
		return nil
	}
	next, err := q.OldestAddress(ctx, customerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return q.SetDefaultAddress(ctx, customersdb.SetDefaultAddressParams{CustomerID: customerID, ID: next})
}
