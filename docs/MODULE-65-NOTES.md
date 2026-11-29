# V2 module 65: multi-store organizations (build notes)

Spec: `specs-v2/65_multi_store_organizations.txt`. Deferred items are also listed in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202611290087_multistore_orgs.sql`:
  - `organizations` gains `reporting_currency`, `fx_rates` (jsonb, "1 unit of X in the reporting
    currency") and `require_mfa`;
  - new tables `org_access_roles`, `org_member_store_access`, `product_sync_links`,
    `org_settings_templates` and `org_audit_log`;
  - `store_members.managed_by_org` is the organization that manages that membership.
  - The new tables are platform data. They're revoked from `sooquna_app` and `sooquna_readonly`, and use
    `store_ref`, `source_store` and `target_store` as column names. They have no `store_id`, so the RLS
    lint, store export and tenant fixtures don't apply to them.
  - The spec's `org_roles` is named `org_access_roles`, because sqlc already generates `OrgRole` for the
    `org_role` enum.
- **Service** `internal/orgs`, routes under `/admin/v1/orgs/{org}`:
  - `orgs.go`: settings, overview, roles, members, grant and revoke, audit log;
  - `reports.go`: cross-store reports;
  - `sync.go`: product sync;
  - `templates.go`: policy templates;
  - `handler.go`: the HTTP routes.
- **Store staff** (`internal/authz/staff.go`): `UpdateMember` and `RemoveMember` refuse a membership
  that has `managed_by_org` set, with `org_managed` (403). The staff list returns `managed_by_org`.
- **Admin**:
  - `web/admin/src/routes/Org.tsx` at `/org/$org`, with tabs Overview, Members & access, Roles, Reports,
    Product sync, Templates, Audit log and Settings;
  - the store chooser links to it for merchant orgs that have two or more stores;
  - the Team screen shows "Managed by your organization" and hides Remove for those members.
- **Help**: `account/organizations` (English and Arabic).
- **Test**: `internal/adminapi/orgs_test.go`.

## Decisions

- **Store data access.** The org admin reads store data only per store: `tenancy.WithStore` under an
  `authz.Effective` built from the acting member's own membership in that store. It never uses BYPASSRLS
  or a platform read of store tables. The two exceptions read the store list and write org tables.
  - The org owner works through their store ownership.
  - A store the viewer has no access to shows "no access" and is left out of totals.
- **Org roles map to store roles.** A role is a store system role key (03), or a list of permissions
  (API only; the admin offers system roles).
  - **Grant** upserts a `staff` membership in each chosen store, with `managed_by_org`. It takes over an
    existing staff membership, never touches the owner, audits `staff.org_granted` in the store and
    invalidates the authz cache, so access applies on the next request.
  - **Revoke** deletes the org-managed memberships (in all stores or the listed ones) and invalidates
    the cache, so access ends immediately.
  - Changing a role re-applies it everywhere. A role still in use can't be deleted (`org_role_in_use`):
    move or remove those people's access first.
- **"Store owner can't remove org-managed admins without org approval."** The store's own staff
  screens can't change or remove them. Changes go through the org admin. There's no request-approval
  flow; the store owner, who is the org's owner or admin, does it there.
- **Enforced MFA.** Turning it on suspends (status `suspended`) the org-managed memberships of members
  without a second factor. Grant refuses `mfa_required` (409) until they set one up and are granted
  again.
- **Currency conversion** (the acceptance criterion's "documented"):
  - Rates are manual, set by the org in Settings, as "1 unit of the store currency in the reporting
    currency". The reporting currency itself is 1. There's no FX feed, because rates the merchant controls
    match their own books.
  - Money converts with exact rationals (`big.Rat`) and rounds to 3 decimals.
  - A store without a rate is listed as `no_rate` and left out of the totals, rather than counted
    wrongly.
- **Cross-store reports** run the store's own report (`analytics.RunReport`, module 26) in each store where
  the viewer has `analytics.view`.
  - Rows merge on their first column (period, product title, vendor…). Money columns are converted and
    summed, int columns summed, and other values (rates, averages) set to null because they can't be
    added.
  - Totals are the sum of each store's own report totals. So the cross-store total equals the sum of the
    per-store reports by construction, and the test checks it.
- **Product sync** is one-way from a source store, product by product, into chosen target stores.
  - **Ownership defaults**: the source owns title, description, vendor, product type, category, tags,
    SEO, images and variants; the target owns price. Each link can override these.
    - Stock is never synced: each store has its own locations.
    - Owning variants means the source's variant list (matched by SKU, else options). Each existing variant
      keeps the target's price, compare-at and cost.
  - **First sync** creates the target product as a draft, unpublished, with prices converted at org rates.
  - **Conflicts.** `last_written` keeps the source-owned values as last written to the target. If the
    target's value differs from it, someone edited it in the target store, so the sync keeps their value
    and reports a conflict with both values. Resolve with "source" (overwrite, next run) or "target"
    (that field becomes target-owned for this link).
  - **Images** go by the source's CDN URL, imported into the target's own files. They're rewritten only
    when the source's media signature (asset ids and alts) changes. While a source image is still
    processing, photos are skipped and the link stays due, so they arrive a minute later.
  - **Trigger**: `product.updated` in a source store marks its links `needs_sync`. A River periodic job
    runs every minute and syncs up to 200 due links, writing under a system effective in each store
    (products view and edit).
  - Deleting the source product marks the link `error` ("source_gone"). Stop syncing leaves the copy.
- **Templates.** The spec lists shipping, tax, notification templates and policies; this module does
  policies.
  - Push calls `content.UpdatePolicy` per store with the pusher's own permissions there
    (settings.general), using the current version.
  - Policies left empty in the template are left alone.
  - Stores the pusher can't edit come back as `no_access`.
- **Org audit log.** Every org action writes `org_audit_log` with the actor and the store it concerns.
  Store-level effects are also written to that store's own audit log. The log is for managers only.
- **Invitations** use the existing organization invitation flow (V1 05:
  `POST /organizations/{org}/invitations` and `/organizations/accept`). The members tab has the form.

## Deferred (also in DEFERRED.md)

- Consolidated billing (one invoice for the org with per-store lines) waits on billing (29).
- Organization SSO (SAML/OIDC with JIT provisioning) and `org_sso_configs` wait on an enterprise customer
  and IdP to test against.
- Org-scoped API token (30, Plus plan) for ERPs that span stores.
- Ops console org view (31).
- Shipping, tax and notification templates (only policies today).
- Syncing collections and metafields, and per-store translation overrides in sync.
- Cross-store inventory and customer reports. The overview counts customers per store, but customers
  stay per store for privacy, so there's no cross-store customer list.
- Org notifications (23), such as a digest of sync conflicts.
- Analytics warehouse aggregation (ClickHouse), if one is added.
