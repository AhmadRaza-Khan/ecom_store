# Static analysis rules and the reviewed baseline

`.semgrep/sooquna.yml`, run in CI (`semgrep` job) next to gosec.

| Rule | Severity | Catches |
|---|---|---|
| `handler-without-authz` | ERROR | A service method named Create/Update/Delete/… that opens a store transaction without `authz.*` or a listed permission helper |
| `tenant-query-on-raw-pool` | ERROR | Store data read through `TenantDB.Pool()` (outside the tenant transaction) |
| `react-dangerously-set-inner-html` | ERROR | `dangerouslySetInnerHTML` without `sanitizeHtml`/`DOMPurify.sanitize` |
| `sql-string-concat` | WARNING | `Query/Exec/QueryRow(ctx, a + b)` or `fmt.Sprintf` SQL |

ERROR rules must stay at zero on every scan. A justified exception carries
`// nosemgrep: <rule> -- reason` on the line (or the line before, in TSX).

## Reviewed exceptions

| Where | Rule | Why it's safe |
|---|---|---|
| `apps/public.go` token lookup, `apps/partner.go` install code, `authz/staff.go` invitation and ownership-transfer links | tenant-query-on-raw-pool | The secret identifies the store: SECURITY DEFINER functions look it up by hash before a store is known |
| `online-store/Translate.tsx` | react-dangerously-set-inner-html | The API sanitizes every `html` source (`localize.Get`), tested in `TestLocalization` |
| `storeexport/export.go`, `retention/retention.go` | sql-string-concat | Table names from fixed policy lists, quoted with `pgx.Identifier` |

## The `sql-string-concat` baseline (2026-10-21)

When the rule was added, 69 call sites matched. Each was reviewed; in all of them the dynamic part
is one of:

- **Constant fragments**: column lists and joins (`invoiceCols + invoiceFrom`, `productCols`,
  `publishedProduct`, `articleSQL`).
- **WHERE clauses built from fixed conditions** with values as `$n` placeholders
  (`catalog/bulk.go`, `customers/list.go`, `orders/read.go`, `discounts/codes.go`, …).
- **Allowlisted identifiers**: sort orders from fixed maps (`render/data.go sortSQL`,
  `storefrontapi sorts`, `orders sorts`), table names from fixed maps (`tax/service.go`,
  `catalog/metavalue.go`, `platform/sample`, `sample/*`), columns from code (`orders/actions.go set`),
  savepoint names `"r" + strconv.Itoa(i)`.
- **The segment query compiler** (`customers/segmentql`): fields from a fixed map, operators
  from the parser's token set, every value as a `$n` argument.

CI fails only on matches new since the base commit (`--baseline-commit`); a new match needs the
same reasoning, or a parameter.
