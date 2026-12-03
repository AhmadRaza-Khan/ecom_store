package apps

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/eventbridge"
	ebtypes "github.com/aws/aws-sdk-go-v2/service/eventbridge/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jwt"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// Event destinations (specs-v2/67): besides HTTPS endpoints, a webhook
// subscription can deliver into the subscriber's own cloud:
//
//   - Amazon EventBridge: endpoint is an event bus ARN
//     (arn:aws:events:{region}:{account}:event-bus/{name}); we assume the
//     subscriber's IAM role (aws_role_arn) with the store's external id and
//     call PutEvents. No keys of theirs are stored.
//   - Google Cloud Pub/Sub: endpoint is pubsub://{project}:{topic}; the
//     subscriber grants our service account the Pub/Sub Publisher role on the
//     topic, and we publish with the resource id as ordering key.
//
// Same payload and retries as HTTPS; the headers become message attributes
// (EventBridge: detail.metadata), HMAC included. A destination is checked
// with a test event when it's saved, and its errors say what to fix.

// DestinationsConfig is the platform's own cloud identity.
type DestinationsConfig struct {
	// AWS: an IAM user (or role) that may sts:AssumeRole into subscribers'
	// roles. AWSAccountID is shown to merchants for their trust policy.
	AWSAccessKeyID     string `env:"EVENTS_AWS_ACCESS_KEY_ID"`
	AWSSecretAccessKey string `env:"EVENTS_AWS_SECRET_ACCESS_KEY"`
	AWSAccountID       string `env:"EVENTS_AWS_ACCOUNT_ID"`
	// GCP: the service account subscribers grant the publisher role to (its
	// JSON key).
	GCPCredentials string `env:"EVENTS_GCP_CREDENTIALS"`
	// Overrides for tests and local emulators.
	AWSEndpoint    string `env:"EVENTS_AWS_ENDPOINT"`
	PubSubEndpoint string `env:"EVENTS_PUBSUB_ENDPOINT"`
}

const (
	destHTTPS       = "https"
	destEventBridge = "eventbridge"
	destPubSub      = "pubsub"

	cloudConcurrent = 50 // in flight per bus or topic (they take far more than an HTTPS endpoint)
	eventBridgeMax  = 256 << 10
)

var (
	busARNRe  = regexp.MustCompile(`^arn:aws[a-z-]*:events:([a-z0-9-]+):(\d{12}):event-bus/([A-Za-z0-9._/\-]{1,256})$`)
	roleARNRe = regexp.MustCompile(`^arn:aws[a-z-]*:iam::(\d{12}):role/[A-Za-z0-9+=,.@_/\-]{1,512}$`)
	pubsubRe  = regexp.MustCompile(`^pubsub://([a-z][a-z0-9-]{4,28}[a-z0-9]):([A-Za-z][A-Za-z0-9\-_.~+%]{2,254})$`)
)

var deliveriesByDestination = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "webhook_deliveries_total",
	Help: "Webhook delivery attempts by destination type and outcome.",
}, []string{"destination", "outcome"})

// destinationType says where an endpoint delivers.
func destinationType(endpoint string) string {
	switch {
	case strings.HasPrefix(endpoint, "arn:"):
		return destEventBridge
	case strings.HasPrefix(endpoint, "pubsub://"):
		return destPubSub
	}
	return destHTTPS
}

// destConfig is what's sealed in destination_config_enc.
type destConfig struct {
	RoleARN string `json:"role_arn,omitempty"`
}

// DestinationSetup is what a merchant needs to set up a cloud destination.
type DestinationSetup struct {
	EventBridge struct {
		Available  bool   `json:"available"`
		AccountID  string `json:"account_id,omitempty"`  // trust this account…
		ExternalID string `json:"external_id,omitempty"` // …with this external id
	} `json:"eventbridge"`
	PubSub struct {
		Available      bool   `json:"available"`
		ServiceAccount string `json:"service_account,omitempty"` // grant it roles/pubsub.publisher
	} `json:"pubsub"`
	PlanAllows bool `json:"plan_allows"`
}

// destinations delivers to cloud destinations, keeping clients per bus or
// topic (their connection pools and cached credentials).
type destinations struct {
	cfg       DestinationsConfig
	gcpEmail  string
	gcpTokens oauth2.TokenSource
	httpc     *http.Client
	mu        sync.Mutex
	eb        map[string]*eventbridge.Client // role|external id|region
}

func newDestinations(cfg DestinationsConfig) (*destinations, error) {
	d := &destinations{cfg: cfg, eb: map[string]*eventbridge.Client{},
		httpc: &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 100, IdleConnTimeout: 90 * time.Second,
			ForceAttemptHTTP2: true}}}
	if cfg.GCPCredentials != "" {
		var key struct {
			Email      string `json:"client_email"`
			PrivateKey string `json:"private_key"`
			KeyID      string `json:"private_key_id"`
			TokenURI   string `json:"token_uri"`
		}
		if err := json.Unmarshal([]byte(cfg.GCPCredentials), &key); err != nil || key.Email == "" || key.PrivateKey == "" {
			return nil, errors.New("apps: EVENTS_GCP_CREDENTIALS isn't a service account key")
		}
		if key.TokenURI == "" {
			key.TokenURI = "https://oauth2.googleapis.com/token"
		}
		jc := &jwt.Config{Email: key.Email, PrivateKey: []byte(key.PrivateKey), PrivateKeyID: key.KeyID, TokenURL: key.TokenURI,
			Scopes: []string{"https://www.googleapis.com/auth/pubsub"}}
		d.gcpEmail = key.Email
		d.gcpTokens = oauth2.ReuseTokenSource(nil, jc.TokenSource(context.Background()))
	}
	return d, nil
}

func (d *destinations) awsReady() bool {
	return d != nil && d.cfg.AWSAccessKeyID != "" && d.cfg.AWSSecretAccessKey != "" && d.cfg.AWSAccountID != ""
}
func (d *destinations) gcpReady() bool { return d != nil && d.gcpTokens != nil }

// SetDestinations sets up delivery to EventBridge and Pub/Sub.
func (s *Service) SetDestinations(cfg DestinationsConfig) error {
	d, err := newDestinations(cfg)
	if err != nil {
		return err
	}
	s.dest = d
	return nil
}

// externalID is the store's AWS external id (made on first use): it's what
// keeps another store from pointing us at a merchant's role.
func (s *Service) externalID(ctx context.Context, tx db.TenantTx) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT aws_external_id FROM event_destination_settings`).Scan(&id)
	if err == nil {
		return id, nil
	}
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	id = "sooquna-" + base64.RawURLEncoding.EncodeToString(b)
	_, err = tx.Exec(ctx, `INSERT INTO event_destination_settings (store_id, aws_external_id) VALUES ($1, $2) ON CONFLICT (store_id) DO NOTHING`,
		tx.StoreID(), id)
	if err != nil {
		return "", err
	}
	return id, tx.QueryRow(ctx, `SELECT aws_external_id FROM event_destination_settings`).Scan(&id)
}

// DestinationSetup tells the merchant (or app) how to let us deliver.
func (s *Service) DestinationSetup(ctx context.Context) (DestinationSetup, error) {
	var out DestinationSetup
	if _, _, err := s.subscriber(ctx, nil); err != nil {
		return out, err
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		out.PlanAllows = s.planAllowsDestinations(ctx, tx.StoreID())
		if s.dest.awsReady() {
			ext, err := s.externalID(ctx, tx)
			if err != nil {
				return err
			}
			out.EventBridge.Available, out.EventBridge.AccountID, out.EventBridge.ExternalID = true, s.dest.cfg.AWSAccountID, ext
		}
		if s.dest.gcpReady() {
			out.PubSub.Available, out.PubSub.ServiceAccount = true, s.dest.gcpEmail
		}
		return nil
	})
	return out, err
}

// planAllowsDestinations: cloud destinations are an Advanced plan feature
// (plan limit event_destinations).
func (s *Service) planAllowsDestinations(ctx context.Context, storeID uuid.UUID) bool {
	if s.limits == nil {
		return true
	}
	n, err := s.limits.Limit(ctx, storeID, "event_destinations")
	return err == nil && n > 0
}

// validateDestination checks a cloud endpoint's form (send checks the rest).
func (s *Service) validateDestination(ctx context.Context, in *SubscriptionInput) error {
	in.AWSRoleARN = strings.TrimSpace(in.AWSRoleARN)
	switch destinationType(in.Endpoint) {
	case destEventBridge:
		if !s.dest.awsReady() {
			return fieldErr("endpoint", "unavailable", "Amazon EventBridge isn't set up on this platform yet.")
		}
		if !busARNRe.MatchString(in.Endpoint) {
			return fieldErr("endpoint", "invalid", "Use your event bus ARN: arn:aws:events:{region}:{account}:event-bus/{name}.")
		}
		if !roleARNRe.MatchString(in.AWSRoleARN) {
			return fieldErr("aws_role_arn", "invalid", "Give the ARN of the IAM role we assume to send events: arn:aws:iam::{account}:role/{name}.")
		}
	case destPubSub:
		if !s.dest.gcpReady() {
			return fieldErr("endpoint", "unavailable", "Google Cloud Pub/Sub isn't set up on this platform yet.")
		}
		if !pubsubRe.MatchString(in.Endpoint) {
			return fieldErr("endpoint", "invalid", "Use pubsub://{project-id}:{topic-id}.")
		}
		in.AWSRoleARN = ""
	default:
		return nil
	}
	if c, ok := CallerFrom(ctx); ok && !s.planAllowsDestinations(ctx, c.StoreID) {
		return fieldErr("endpoint", "plan", "Cloud event destinations are on the Advanced plan.")
	}
	if sc := current(ctx); sc.ID != uuid.Nil && !s.planAllowsDestinations(ctx, sc.ID) {
		return fieldErr("endpoint", "plan", "Cloud event destinations are on the Advanced plan.")
	}
	return nil
}

// sendCloud delivers to EventBridge or Pub/Sub.
func (s *Service) sendCloud(ctx context.Context, t target, a DeliverArgs, headers map[string]string) result {
	r := result{headers: headers, sentBody: a.Body, startedAt: s.now()}
	var err error
	var status int
	switch destinationType(t.endpoint) {
	case destEventBridge:
		status, r.response, err = s.dest.putEvent(ctx, t, a, headers)
	case destPubSub:
		status, r.response, err = s.dest.publish(ctx, t.endpoint, a, headers)
	default:
		err = errors.New("unknown destination")
	}
	r.latency = s.now().Sub(r.startedAt)
	r.status = status
	if err != nil {
		r.err = err.Error()
	} else {
		r.ok = true
		if r.status == 0 {
			r.status = http.StatusOK
		}
	}
	return r
}

// ---------- Amazon EventBridge ----------

func (d *destinations) ebClient(roleARN, externalID, region string) *eventbridge.Client {
	key := roleARN + "|" + externalID + "|" + region
	d.mu.Lock()
	defer d.mu.Unlock()
	if c, ok := d.eb[key]; ok {
		return c
	}
	base := aws.Config{Region: region, HTTPClient: d.httpc,
		Credentials: credentials.NewStaticCredentialsProvider(d.cfg.AWSAccessKeyID, d.cfg.AWSSecretAccessKey, "")}
	stsc := sts.NewFromConfig(base, func(o *sts.Options) {
		if d.cfg.AWSEndpoint != "" {
			o.BaseEndpoint = aws.String(d.cfg.AWSEndpoint)
		}
	})
	creds := aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(stsc, roleARN, func(o *stscreds.AssumeRoleOptions) {
		o.ExternalID = aws.String(externalID)
		o.RoleSessionName = "sooquna-webhooks"
		o.Duration = time.Hour
	}))
	c := eventbridge.NewFromConfig(aws.Config{Region: region, HTTPClient: d.httpc, Credentials: creds}, func(o *eventbridge.Options) {
		if d.cfg.AWSEndpoint != "" {
			o.BaseEndpoint = aws.String(d.cfg.AWSEndpoint)
		}
		o.RetryMaxAttempts = 2 // the job retries with backoff
	})
	if len(d.eb) > 5000 { // bounded: rebuilt on demand
		clear(d.eb)
	}
	d.eb[key] = c
	return c
}

func (d *destinations) putEvent(ctx context.Context, t target, a DeliverArgs, headers map[string]string) (int, string, error) {
	m := busARNRe.FindStringSubmatch(t.endpoint)
	if m == nil {
		return 0, "", errors.New("not an event bus ARN")
	}
	detail, err := json.Marshal(map[string]any{"metadata": headers, "payload": json.RawMessage(a.Body)})
	if err != nil {
		return 0, "", err
	}
	if len(detail) > eventBridgeMax {
		var head struct {
			ID        any `json:"id"`
			UpdatedAt any `json:"updated_at"`
		}
		_ = json.Unmarshal([]byte(a.Body), &head)
		detail, _ = json.Marshal(map[string]any{"metadata": headers, "payload": map[string]any{"id": head.ID, "updated_at": head.UpdatedAt, "truncated": true}})
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := d.ebClient(t.roleARN, t.externalID, m[1]).PutEvents(ctx, &eventbridge.PutEventsInput{Entries: []ebtypes.PutEventsRequestEntry{{
		EventBusName: aws.String(t.endpoint),
		Source:       aws.String("sooquna"),
		DetailType:   aws.String(a.Topic),
		Detail:       aws.String(string(detail)),
		Time:         aws.Time(a.TriggeredAt),
	}}})
	if err != nil {
		return statusOf(err), "", explainAWS(err, t)
	}
	if out.FailedEntryCount > 0 && len(out.Entries) > 0 {
		e := out.Entries[0]
		return http.StatusBadRequest, "", fmt.Errorf("EventBridge refused the event: %s %s", aws.ToString(e.ErrorCode), aws.ToString(e.ErrorMessage))
	}
	id := ""
	if len(out.Entries) > 0 {
		id = aws.ToString(out.Entries[0].EventId)
	}
	return http.StatusOK, `{"event_id":"` + id + `"}`, nil
}

func statusOf(err error) int {
	var re interface{ HTTPStatusCode() int }
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

// explainAWS turns AWS errors into what the merchant should fix.
func explainAWS(err error, t target) error {
	var ae smithy.APIError
	if !errors.As(err, &ae) {
		return fmt.Errorf("couldn't reach Amazon EventBridge: %w", err)
	}
	var oe *smithy.OperationError
	op := ""
	if errors.As(err, &oe) {
		op = oe.Operation()
	}
	switch {
	case op == "AssumeRole" || ae.ErrorCode() == "AccessDenied" && strings.Contains(err.Error(), "AssumeRole"):
		return fmt.Errorf("we couldn't assume the role %s: its trust policy must allow our AWS account with the external id shown in the setup (%s)",
			t.roleARN, ae.ErrorCode())
	case ae.ErrorCode() == "AccessDeniedException":
		return fmt.Errorf("the role %s can't send events to this bus: allow events:PutEvents on %s in its policy", t.roleARN, t.endpoint)
	case ae.ErrorCode() == "ResourceNotFoundException":
		return fmt.Errorf("the event bus %s doesn't exist (check its name and region)", t.endpoint)
	case ae.ErrorCode() == "ThrottlingException":
		return errors.New("events are being throttled by Amazon EventBridge; they'll be retried")
	}
	return fmt.Errorf("the event wasn't accepted by Amazon EventBridge: %s: %s", ae.ErrorCode(), ae.ErrorMessage())
}

// ---------- Google Cloud Pub/Sub ----------

func (d *destinations) publish(ctx context.Context, endpoint string, a DeliverArgs, headers map[string]string) (int, string, error) {
	m := pubsubRe.FindStringSubmatch(endpoint)
	if m == nil {
		return 0, "", errors.New("not a pubsub:// address")
	}
	project, topic := m[1], m[2]
	attrs := map[string]string{}
	for k, v := range headers {
		if k == "Content-Type" || k == "User-Agent" {
			continue
		}
		attrs[strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(k, "X-Sooquna-"), "-", "_"))] = v
	}
	msg := map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(a.Body)), "attributes": attrs}
	if a.ResourceID != "" {
		msg["orderingKey"] = a.ResourceID
	}
	body, _ := json.Marshal(map[string]any{"messages": []any{msg}})
	base := d.cfg.PubSubEndpoint
	if base == "" {
		base = "https://pubsub.googleapis.com"
	}
	tok, err := d.gcpTokens.Token()
	if err != nil {
		return 0, "", fmt.Errorf("couldn't sign in to Google Cloud: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("%s/v1/projects/%s/topics/%s:publish", strings.TrimRight(base, "/"), project, topic),
		bytes.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	tok.SetAuthHeader(req)
	resp, err := d.httpc.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("couldn't reach Google Cloud Pub/Sub: %w", err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, logSnippet))
	if resp.StatusCode == http.StatusOK {
		return resp.StatusCode, string(out), nil
	}
	var e struct {
		Error struct {
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	_ = json.Unmarshal(out, &e)
	switch e.Error.Status {
	case "PERMISSION_DENIED":
		err = fmt.Errorf("our service account %s can't publish to %s: grant it the Pub/Sub Publisher role (roles/pubsub.publisher) on the topic", d.gcpEmail, topic)
	case "NOT_FOUND":
		err = fmt.Errorf("the topic %s doesn't exist in the project %s", topic, project)
	case "RESOURCE_EXHAUSTED":
		err = errors.New("messages are being throttled by Pub/Sub; they'll be retried")
	default:
		err = fmt.Errorf("the message wasn't accepted by Pub/Sub: %d %s", resp.StatusCode, firstNonEmpty(e.Error.Message, strings.TrimSpace(string(out))))
	}
	return resp.StatusCode, string(out), err
}
