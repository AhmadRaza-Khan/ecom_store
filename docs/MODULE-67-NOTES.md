# V2 module 67: event destinations (build notes)

Spec: `specs-v2/67_webhook_event_destinations.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202612030094_event_destinations.sql`: `webhook_subscriptions.destination_type` (https, eventbridge,
  pubsub) and `destination_config_enc` (`{"role_arn"}` sealed with the subscription id); the endpoint check now
  depends on the type; `event_destination_settings` (the store's AWS external id); plan limit `event_destinations`
  (500 on Advanced and Development, 0 below).
- **Destinations** (`internal/apps/destinations.go`): the subscription's endpoint says where it goes, as on Shopify:
  an `https://` URL, an EventBridge bus ARN (with `aws_role_arn`), or `pubsub://{project}:{topic}`.
  - EventBridge: our platform IAM identity assumes the merchant's role (STS, the store's external id, a cached
    session per role and region) and calls PutEvents: source `sooquna`, detail-type the topic, detail
    `{metadata: the X-Sooquna-* headers, payload}` (cut to `{id, updated_at, truncated}` past 256 KB).
  - Pub/Sub: REST publish with our service account's token (JWT flow, no gRPC client): data is the payload,
    attributes are the headers (`topic`, `webhook_id`, `event_id`, `api_version`, `store_domain`, `triggered_at`,
    `hmac_sha256`, …), ordering key the resource id (`DeliverArgs.ResourceID`).
  - Errors become what to fix: the role's trust policy, `events:PutEvents` on the bus, the publisher role on the
    topic, a missing bus or topic.
  - Clients and connection pools per destination; 50 in flight per bus or topic (HTTPS endpoints: 10).
- **Webhooks** (`internal/apps/webhooks.go`): delivery picks HTTPS or cloud in `send`; the job, retries over 48
  hours, circuit breaker, auto-disable with emails, the delivery log, resend and test sends are shared. Saving a
  cloud destination (create, or update with a new endpoint or role) sends a test event first and refuses the save
  with the reason. Metric `webhook_deliveries_total{destination,outcome}`.
- **Config**: `EVENTS_AWS_ACCESS_KEY_ID`, `EVENTS_AWS_SECRET_ACCESS_KEY`, `EVENTS_AWS_ACCOUNT_ID`,
  `EVENTS_GCP_CREDENTIALS` (and `EVENTS_AWS_ENDPOINT`, `EVENTS_PUBSUB_ENDPOINT` for tests). Without them, each
  destination shows as unavailable; HTTPS webhooks are unaffected.
- **API**: `GET /webhooks/destinations` (our account, the store's external id, our service account, whether the
  plan allows it); `aws_role_arn` on subscriptions; `destination_type` in responses. Apps can use it too.
- **Admin**: the webhook sheet's **Send to** (HTTPS, Amazon EventBridge, Google Cloud Pub/Sub) with the values to
  copy, the IAM policies and the gcloud command; the list shows the destination.
- **Docs and help**: the developer guide's "Cloud event destinations", the API reference, help
  `account/event-destinations` (en/ar).

## Decisions

- **Merchant's own bus and role**, not EventBridge partner sources (those need AWS Partner registration; deferred).
  Role assumption means we store no customer credentials, as the spec prefers.
- **Pub/Sub over REST** with `golang.org/x/oauth2/jwt`: no new Google dependency; only two small AWS modules were
  added (STS, EventBridge).
- **One call per delivery**: the existing per-webhook jobs keep at-least-once delivery, retries and the log
  identical across destinations. The 10k/min burst target relies on the webhook workers (20 by default) and 50
  in flight per topic; batching is deferred. The burst check is in PRE-LAUNCH.
