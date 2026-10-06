package catalog

import "context"

// RunImportForTest runs a product CSV import synchronously (tests in other
// packages, e.g. inventory checking "Variant Inventory Qty").
func RunImportForTest(ctx context.Context, s *Service, a ImportArgs) (ImportResult, error) {
	return s.runImport(ctx, a, func(int) error { return nil })
}
