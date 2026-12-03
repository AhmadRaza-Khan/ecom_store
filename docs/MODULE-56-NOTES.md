# V2 module 56: GraphQL Admin and Storefront API (build notes)

Spec: `specs-v2/56_graphql_api.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Schemas** `api/graphql/admin-2026-10.graphql` and `api/graphql/storefront-2026-10.graphql`: the contract, next to the
  OpenAPI document. gqlgen (schema-first) generates `internal/gql/{admin,storefront}/generated.go` and models;
  `make graphql` regenerates; `TestGeneratedFromSchema` fails when the schema changed without it.
- **Shared** `internal/gql`: global ids (`gid://sooquna/{Type}/{uuid}`, bare uuids accepted), Relay paging
  (first/after, last/before, up to 250; keyset SQL with the cursor cast to the sort column's type so indexes work),
  query cost and depth (`CostExtension`), the HTTP handler (POST and GET, introspection on, persisted queries,
  errors with `extensions.code`).
- **Admin GraphQL** `internal/gql/admin`, mounted at `/admin/api/{version}/graphql.json` behind the app-token
  middleware (`adminapi/graphql.go`):
  - Reads: per-request dataloaders (`loaders.go`, dataloadgen): every relation is one query per batch (a page of 50
    orders with lines and customers is 3 data queries; the test checks at most 5). Paged relations of many parents
    (a collection's products, a customer's orders) are one windowed query per page request. Permissions, the 60-day
    order window, staff location scope, PII masking (as REST: emails and phones masked without
    `read_customer_pii`) and cost visibility follow REST. Queries run with the scopes' read permissions only.
  - Writes: mutations call the REST routes in-process (`adminapi.PublicCall`, fresh route context and an idempotency
    key for POSTs), so validation, audit rows, events and webhooks are REST's. REST validation errors become
    `userErrors` (field paths in camelCase); access errors are `ACCESS_DENIED`. Updates are partial: the current
    resource is read, the changes applied, and sent back with its version.
  - Cost: object 1, connection 2 + page size × node cost, mutation 10; max 1,000 per query, depth 10, refused before
    running. Bucket per app per store (staff: per user) in Valkey: 1,000 points, 50/s refill (× the plan's API rate
    over Basic's); unused cost refunded; `extensions.cost` reports requested, actual and the bucket. The REST request
    limiter skips `/graphql.json`.
  - Bulk: `bulkOperationRunQuery` validates the query (one top-level connection), stores it in `bulk_operations`
    (`resource = graphql`), and the bulk worker pages through it (250 at a time, no cost limit) into JSONL with
    nested connections' nodes as lines with `__parentId`. One at a time per app; `bulk_operations/finish` webhook
    (sent only to the app that started it) for GraphQL and REST bulk exports.
  - The admin's explorer: `POST /api/stores/{id}/graphql` as the staff member (their permissions), with a synthetic
    caller holding every scope so only permissions decide; app-only mutations (bulk, webhooks) refuse.
- **Storefront GraphQL** `internal/gql/storefront`, mounted by `storefrontapi.SetGraphQL` behind the storefront token:
  resolvers call the Storefront REST routes in-process (`storefrontapi.Service.Call`), which already load products
  in batches with their variants and images, so the data, languages and prices are REST's. Carts map to the hosted
  carts (`checkoutUrl` is the hand-off link); `customerAccessTokenCreate` and `customer(customerAccessToken:)`.
  GET queries reading no cart or customer get `Cache-Control: public, max-age=60` (persisted queries looked up to
  decide); no mutations over GET.
- **Admin UI**: Settings › Apps › GraphQL explorer (`routes/settings/GraphQLExplorer.tsx`): query and variables,
  Ctrl+Enter, the result with its cost, a schema browser from introspection.
- **Docs**: `web/marketing/scripts/docs-graphql.mjs` generates the reference (overview, queries, mutations, types for
  each API) from `api/graphql` and publishes the schema files; the developer guide's GraphQL section; help
  `account/apps`.
- **Elsewhere**: `ratelimit.Limiter.Take` (weighted take and refund); `db.Options.Tracer` (tests count queries);
  `app.Services.Tenant/Cache`.

## Decisions

- **Reads by loaders, writes by REST.** Batched SQL meets the N+1 rule and the 5-query target; REST for writes keeps
  one set of validation and side effects. Field formats (money as decimal strings, PII masking) match REST.
- **Storefront GraphQL over Storefront REST**: its handlers are already batched, so no second read layer.
- **A light explorer** instead of GraphiQL: no editor bundle in the admin; the reference documents the schema.
- **Cost model like the common one** (objects 1, connections by page size), with refunds from what really resolved.

## Acceptance

- 50 orders with lines and customers: at most 5 data queries (`TestAdminGraphQL`, counted with a query tracer).
- An over-cost query is refused before running with `MAX_COST_EXCEEDED` and the computed cost.
- Bulk export: tested end to end on a small store (JSONL lines validated, `__parentId` on nested lines). The 1M
  products run is in PRE-LAUNCH (needs a large dataset).
