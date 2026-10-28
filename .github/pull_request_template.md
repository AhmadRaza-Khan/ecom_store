## What and why

## Security review (spec 34 §6)

<!-- Two minutes per change; longer for a new module. Strike what doesn't apply. -->
- New public endpoints or inputs: authentication, permission (`authz.Decl`), size limits, validation
- Store data: read and written inside a tenant transaction; new tenant tables have RLS, a fixture
  (`tenantfixtures`) and an export policy (`storeexport/tables.go`)
- Outbound requests to merchant-supplied URLs go through `netsafe`
- Secrets: encrypted at rest, never logged, never returned after saving
- Personal data: retention decided (`docs/security/retention.md`)
- Checkout or payments: script inventory and SAQ A scope unchanged (`docs/security/pci.md`)
- Threat model updated if this adds a trust boundary (`docs/security/threat-model.md`)

## Tested

<!-- What you ran, and what CI covers (specs 37 §2): Go tests with -race and
the coverage floors, admin tests, lint, semgrep, migrations, Playwright smoke.
New behaviour comes with a test at the lowest layer that can catch it
(docs/TESTING.md). A flaky test is quarantined with an owner and a date,
never retried away. -->
- [ ] Tests added or updated for the change
- [ ] OpenAPI snapshot / API examples regenerated if the Admin API changed
- [ ] English and Arabic strings both added for new text
