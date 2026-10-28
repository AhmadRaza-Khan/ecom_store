# Release checklist

Copy this into the release's issue or PR, tick each line, and link the
evidence (runs, docs, notes). A line that doesn't apply is struck through
with the reason, not deleted. (specs 37 §3)

```
Release: vX.Y.Z    Candidate digest: sha256:…    Previous digest: sha256:…

[ ] Changelog updated; merchant-facing release notes written if anything visible changed
    (web/marketing changelog, help center)
[ ] Migrations reviewed: locks (no long ACCESS EXCLUSIVE on big tables, indexes CONCURRENTLY),
    backward compatible with the previous release's code, data migrations batched
[ ] Feature flags: default state of each new flag confirmed, and who turns it on when
[ ] Staging E2E passed on the candidate digest (e2e workflow, full run, link)
[ ] Load smoke passed on staging: k6 scripts in load/ with -e SCALE=0.05 (summaries attached);
    full load run before a major release
[ ] Rollback plan: previous digest noted above; migrations safe to leave applied, or the down
    plan written
[ ] Docs updated: developer docs (specs 33), API reference (OpenAPI snapshot), help center
[ ] Monitoring: metrics, alerts and dashboards for the new features exist and were seen firing
    in staging
[ ] Translations complete: English and Arabic, admin missing-key check green, theme locales
    reviewed (no "NEEDS NATIVE REVIEW" left in shipped strings)
[ ] Security: semgrep, govulncheck, gitleaks green on the candidate; threat model updated if a
    trust boundary changed
[ ] Pre-launch items (docs/PRE-LAUNCH.md) that this release depends on are done
```

After the deploy: watch error rates and checkout success for 30 minutes, and
post the release notes.
