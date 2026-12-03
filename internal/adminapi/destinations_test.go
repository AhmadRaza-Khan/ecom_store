package adminapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/apps"
	"github.com/sooquna/sooquna/internal/platform/cache"
)

// Event destinations (specs-v2/67): webhooks into Amazon EventBridge and
// Google Cloud Pub/Sub, against fake AWS and Google endpoints.

type fakeClouds struct {
	mu       sync.Mutex
	assumed  []url.Values
	events   []map[string]any
	messages []map[string]any
}

func newFakeAWS(t *testing.T, f *fakeClouds) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		if target := r.Header.Get("X-Amz-Target"); strings.HasSuffix(target, "PutEvents") {
			var in struct {
				Entries []map[string]any `json:"Entries"`
			}
			_ = json.Unmarshal(body, &in)
			w.Header().Set("Content-Type", "application/x-amz-json-1.1")
			bus, _ := in.Entries[0]["EventBusName"].(string)
			if strings.Contains(bus, "event-bus/missing") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"__type":"ResourceNotFoundException","message":"Event bus missing does not exist."}`))
				return
			}
			if !strings.Contains(r.Header.Get("Authorization"), "Credential=ASIA_ASSUMED/") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"__type":"AccessDeniedException","message":"not with these credentials"}`))
				return
			}
			f.events = append(f.events, in.Entries[0])
			_, _ = w.Write([]byte(`{"FailedEntryCount":0,"Entries":[{"EventId":"ev-1"}]}`))
			return
		}
		form, _ := url.ParseQuery(string(body))
		if form.Get("Action") != "AssumeRole" {
			http.Error(w, "unexpected "+string(body), http.StatusBadRequest)
			return
		}
		f.assumed = append(f.assumed, form)
		w.Header().Set("Content-Type", "text/xml")
		if strings.Contains(form.Get("RoleArn"), "role/untrusted") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not authorized to perform sts:AssumeRole</Message></Error></ErrorResponse>`))
			return
		}
		_, _ = w.Write([]byte(`<AssumeRoleResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><AssumeRoleResult><Credentials>` +
			`<AccessKeyId>ASIA_ASSUMED</AccessKeyId><SecretAccessKey>secret</SecretAccessKey><SessionToken>token</SessionToken>` +
			`<Expiration>2099-01-01T00:00:00Z</Expiration></Credentials><AssumedRoleUser><Arn>arn:aws:sts::123456789012:assumed-role/x/y</Arn>` +
			`<AssumedRoleId>AROA:y</AssumedRoleId></AssumedRoleUser></AssumeRoleResult></AssumeRoleResponse>`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newFakeGoogle(t *testing.T, f *fakeClouds) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":3600}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/topics/denied:"):
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"User not authorized to perform this action.","status":"PERMISSION_DENIED"}}`))
			return
		case strings.Contains(r.URL.Path, "/topics/nope:"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":404,"message":"Resource not found","status":"NOT_FOUND"}}`))
			return
		}
		var in struct {
			Messages []map[string]any `json:"messages"`
		}
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &in)
		f.mu.Lock()
		m := in.Messages[0]
		m["path"] = r.URL.Path
		f.messages = append(f.messages, m)
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"messageIds":["1"]}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func eventsServiceAccount(t *testing.T, tokenURL string) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	b, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "webhooks@sooquna-events.iam.gserviceaccount.com",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "private_key_id": "k1", "token_uri": tokenURL})
	return string(b)
}

func TestEventDestinations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	own := plain(e.ownerID)
	f := &fakeClouds{}
	aws, google := newFakeAWS(t, f), newFakeGoogle(t, f)

	// Not set up on the platform: refused with a clear reason.
	status, out := e.do(own, http.MethodPost, e.store("/webhooks"), map[string]any{"topic": "products/create",
		"endpoint": "pubsub://shop-data:sooquna-events"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	require.NoError(t, e.svc.Apps.SetDestinations(apps.DestinationsConfig{AWSAccessKeyID: "AKIAPLATFORM", AWSSecretAccessKey: "s",
		AWSAccountID: "111122223333", AWSEndpoint: aws.URL, GCPCredentials: eventsServiceAccount(t, google.URL+"/token"), PubSubEndpoint: google.URL}))

	// The plan: cloud destinations are an Advanced feature.
	status, out = e.do(own, http.MethodPost, e.store("/webhooks"), map[string]any{"topic": "products/create",
		"endpoint": "pubsub://shop-data:sooquna-events"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	assert.Contains(t, fmt.Sprint(out), "Advanced")
	_, err := e.owner.Exec(ctx, `UPDATE plans SET limits = limits || '{"event_destinations": 500}'`)
	require.NoError(t, err)
	require.NoError(t, e.rc.Del(ctx, cache.ForStore(e.storeID).Key("plan")).Err())

	// Setup: our account, the store's external id, our service account.
	status, setup := e.do(own, http.MethodGet, e.store("/webhooks/destinations"), nil)
	require.Equal(t, http.StatusOK, status, "%v", setup)
	eb := setup["eventbridge"].(map[string]any)
	assert.Equal(t, "111122223333", eb["account_id"])
	ext := eb["external_id"].(string)
	assert.True(t, strings.HasPrefix(ext, "sooquna-"))
	assert.Equal(t, "webhooks@sooquna-events.iam.gserviceaccount.com", setup["pubsub"].(map[string]any)["service_account"])
	assert.Equal(t, true, setup["plan_allows"])

	// Misconfigurations are caught at save, with what to fix.
	bus := "arn:aws:events:eu-west-1:123456789012:event-bus/sooquna"
	role := "arn:aws:iam::123456789012:role/sooquna-webhooks"
	cases := []struct {
		body  map[string]any
		field string
		says  string
	}{
		{map[string]any{"endpoint": bus}, "aws_role_arn", "IAM role"},
		{map[string]any{"endpoint": "arn:aws:events:eu-west-1:123456789012:rule/x", "aws_role_arn": role}, "endpoint", "event bus ARN"},
		{map[string]any{"endpoint": bus, "aws_role_arn": "arn:aws:iam::123456789012:role/untrusted"}, "aws_role_arn", "trust policy"},
		{map[string]any{"endpoint": "arn:aws:events:eu-west-1:123456789012:event-bus/missing", "aws_role_arn": role}, "endpoint", "doesn't exist"},
		{map[string]any{"endpoint": "pubsub://shop-data:denied"}, "endpoint", "Pub/Sub Publisher"},
		{map[string]any{"endpoint": "pubsub://shop-data:nope"}, "endpoint", "doesn't exist"},
		{map[string]any{"endpoint": "pubsub://x:y"}, "endpoint", "pubsub://"},
	}
	for _, c := range cases {
		c.body["topic"] = "products/create"
		status, out := e.do(own, http.MethodPost, e.store("/webhooks"), c.body)
		require.Equal(t, http.StatusUnprocessableEntity, status, "%v", c.body)
		assert.Contains(t, fmt.Sprint(out), c.field, "%v", c.body)
		assert.Contains(t, fmt.Sprint(out), c.says, "%v", c.body)
	}

	// EventBridge: the role is assumed with the external id; the test event arrived.
	status, sub := e.do(own, http.MethodPost, e.store("/webhooks"), map[string]any{"topic": "products/create", "endpoint": bus, "aws_role_arn": role})
	require.Equal(t, http.StatusCreated, status, "%v", sub)
	assert.Equal(t, "eventbridge", sub["destination_type"])
	assert.Equal(t, role, sub["aws_role_arn"])
	f.mu.Lock()
	require.NotEmpty(t, f.assumed)
	assert.Equal(t, ext, f.assumed[len(f.assumed)-1].Get("ExternalId"))
	assert.Equal(t, role, f.assumed[len(f.assumed)-1].Get("RoleArn"))
	require.Len(t, f.events, 1, "the save sent a test event")
	f.mu.Unlock()
	var enc []byte
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT destination_config_enc FROM webhook_subscriptions WHERE id = $1`, sub["id"]).Scan(&enc))
	assert.NotContains(t, string(enc), "sooquna-webhooks", "the role is sealed")

	// Pub/Sub.
	status, psub := e.do(own, http.MethodPost, e.store("/webhooks"), map[string]any{"topic": "products/create", "endpoint": "pubsub://shop-data:sooquna-events"})
	require.Equal(t, http.StatusCreated, status, "%v", psub)
	assert.Equal(t, "pubsub", psub["destination_type"])

	// A real event goes to both, with the same payload and metadata.
	f.mu.Lock()
	f.events, f.messages = nil, nil
	f.mu.Unlock()
	p := e.createProduct(sized("Cloud chair", "cloud-chair"))
	e.drainEvents()
	require.Equal(t, 2, e.deliverWebhooks())
	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.events, 1)
	ev := f.events[0]
	assert.Equal(t, bus, ev["EventBusName"])
	assert.Equal(t, "products/create", ev["DetailType"])
	assert.Equal(t, "sooquna", ev["Source"])
	var detail struct {
		Metadata map[string]string `json:"metadata"`
		Payload  map[string]any    `json:"payload"`
	}
	require.NoError(t, json.Unmarshal([]byte(ev["Detail"].(string)), &detail))
	assert.Equal(t, p["id"], detail.Payload["id"])
	assert.Equal(t, "products/create", detail.Metadata["X-Sooquna-Topic"])
	assert.NotEmpty(t, detail.Metadata["X-Sooquna-Hmac-Sha256"])
	assert.NotEmpty(t, detail.Metadata["X-Sooquna-Webhook-Id"])

	require.Len(t, f.messages, 1)
	m := f.messages[0]
	assert.Equal(t, "/v1/projects/shop-data/topics/sooquna-events:publish", m["path"])
	assert.Equal(t, p["id"], m["orderingKey"], "ordered by resource")
	attrs := m["attributes"].(map[string]any)
	assert.Equal(t, "products/create", attrs["topic"])
	assert.NotEmpty(t, attrs["webhook_id"])
	assert.NotEmpty(t, attrs["hmac_sha256"])
	assert.NotEmpty(t, attrs["api_version"])
	data, _ := base64.StdEncoding.DecodeString(m["data"].(string))
	var payload map[string]any
	require.NoError(t, json.Unmarshal(data, &payload))
	assert.Equal(t, p["id"], payload["id"])

	// The log shows cloud deliveries like HTTPS ones.
	status, log := e.do(own, http.MethodGet, e.store("/webhooks/"+psub["id"].(string)+"/deliveries"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.NotEmpty(t, log["data"])
}
