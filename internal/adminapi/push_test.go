package adminapi

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/notify"
)

// fakePush is a browser push service and Expo's push API in one.
type fakePush struct {
	mu       sync.Mutex
	web      [][]byte // decrypted payloads
	expo     []map[string]any
	gone     bool
	uaPriv   *ecdh.PrivateKey
	authSec  []byte
	vapidPub *ecdsa.PublicKey
	t        *testing.T
}

// decrypt opens an aes128gcm Web Push message as the browser does (RFC 8291).
func (f *fakePush) decrypt(body []byte) []byte {
	salt, idlen := body[:16], int(body[20])
	_ = binary.BigEndian.Uint32(body[16:20])
	asPub, err := ecdh.P256().NewPublicKey(body[21 : 21+idlen])
	require.NoError(f.t, err)
	shared, err := f.uaPriv.ECDH(asPub)
	require.NoError(f.t, err)
	prkKey, _ := hkdf.Extract(sha256.New, shared, f.authSec)
	ikm, _ := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(f.uaPriv.PublicKey().Bytes())+string(asPub.Bytes()), 32)
	prk, _ := hkdf.Extract(sha256.New, ikm, salt)
	cek, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, body[21+idlen:], nil)
	require.NoError(f.t, err, "the message decrypts with the browser's keys")
	require.Equal(f.t, byte(2), plain[len(plain)-1])
	return plain[:len(plain)-1]
}

// checkVAPID verifies the ES256 token the push service gets.
func (f *fakePush) checkVAPID(header string) {
	t, _, ok := strings.Cut(strings.TrimPrefix(header, "vapid t="), ", k=")
	require.True(f.t, ok, header)
	parts := strings.Split(t, ".")
	require.Len(f.t, parts, 3)
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	require.Len(f.t, sig, 64)
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	assert.True(f.t, ecdsa.Verify(f.vapidPub, h[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])), "VAPID signature")
	claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
	assert.Contains(f.t, string(claims), `"sub":"mailto:support@sooquna.com"`)
}

func (f *fakePush) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	switch r.URL.Path {
	case "/expo":
		var msgs []map[string]any
		_ = json.Unmarshal(body, &msgs)
		f.expo = append(f.expo, msgs...)
		data := make([]map[string]any, len(msgs))
		for i := range msgs {
			data[i] = map[string]any{"status": "ok", "id": "t"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	default:
		if f.gone {
			w.WriteHeader(http.StatusGone)
			return
		}
		assert.Equal(f.t, "aes128gcm", r.Header.Get("Content-Encoding"))
		f.checkVAPID(r.Header.Get("Authorization"))
		f.web = append(f.web, f.decrypt(body))
		w.WriteHeader(http.StatusCreated)
	}
}

func (e *env) runPushJobs() int {
	e.t.Helper()
	rows, err := e.owner.Query(context.Background(), `SELECT id, args FROM river_job WHERE kind = 'notify.push' AND state = 'available' ORDER BY id`)
	require.NoError(e.t, err)
	type job struct {
		id   int64
		args notify.PushArgs
	}
	var list []job
	for rows.Next() {
		var j job
		var raw []byte
		require.NoError(e.t, rows.Scan(&j.id, &raw))
		require.NoError(e.t, json.Unmarshal(raw, &j.args))
		list = append(list, j)
	}
	rows.Close()
	w := &notify.PushWorker{Notify: e.svc.Notify}
	for _, j := range list {
		require.NoError(e.t, w.Work(context.Background(), &river.Job[notify.PushArgs]{JobRow: &rivertype.JobRow{ID: j.id}, Args: j.args}))
		_, err := e.owner.Exec(context.Background(), `UPDATE river_job SET state = 'completed', finalized_at = now() WHERE id = $1`, j.id)
		require.NoError(e.t, err)
	}
	return len(list)
}

// TestPushNotifications: a new order reaches the owner's installed admin
// (Web Push, encrypted, VAPID-signed) and phone (Expo), per their choices.
func TestPushNotifications(t *testing.T) {
	e := newEnv(t)
	owner := plain(e.ownerID)
	st := e.stocked("Push Tee", "50", 10)

	vapid, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	priv, _ := vapid.Bytes()
	uaPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	require.NoError(t, err)
	authSec := make([]byte, 16)
	_, _ = rand.Read(authSec)
	f := &fakePush{t: t, uaPriv: uaPriv, authSec: authSec, vapidPub: &vapid.PublicKey}
	srv := httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	e.svc.Notify.SetPush(notify.PushConfig{VAPIDPrivate: base64.RawURLEncoding.EncodeToString(priv), VAPIDSubject: "mailto:support@sooquna.com",
		ExpoURL: srv.URL + "/expo"})
	e.svc.Notify.SetPushHTTPClient(srv.Client())

	status, cfg := e.do(owner, http.MethodGet, e.store("/push/config"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, true, cfg["web_push"])
	assert.NotEmpty(t, cfg["web_push_key"])

	enc := base64.RawURLEncoding.EncodeToString
	status, out := e.do(owner, http.MethodPost, e.store("/push/devices"), map[string]any{"provider": "webpush", "endpoint": srv.URL + "/push/abc",
		"keys": map[string]any{"p256dh": enc(uaPriv.PublicKey().Bytes()), "auth": enc(authSec)}, "device_name": "Chrome on Android"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/push/devices"), map[string]any{"provider": "expo", "platform": "ios",
		"endpoint": "ExponentPushToken[xyz123]", "app_version": "1.0.0", "device_name": "iPhone"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodPost, e.store("/push/devices"), map[string]any{"provider": "expo", "platform": "ios", "endpoint": "nope"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, devs := e.do(owner, http.MethodGet, e.store("/push/devices"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, devs["data"], 2)

	// A new order: both devices.
	o := e.draftOrder(st.variant, 1, true)
	e.runPushJobs()
	require.Len(t, f.web, 1)
	var p map[string]any
	require.NoError(t, json.Unmarshal(f.web[0], &p))
	assert.Equal(t, "new_order", p["type"])
	assert.Contains(t, p["title"], o["name"])
	assert.True(t, strings.HasSuffix(p["link"].(string), "/orders/"+o["id"].(string)), "the admin page: %v", p["link"])
	require.Len(t, f.expo, 1)
	assert.Equal(t, "ExponentPushToken[xyz123]", f.expo[0]["to"])
	assert.Equal(t, "cha_ching.wav", f.expo[0]["sound"])

	// Switched off for new orders: nothing.
	status, prefs := e.do(owner, http.MethodPut, e.store("/push/prefs"), map[string]any{"new_order": false})
	require.Equal(t, http.StatusOK, status, "%v", prefs)
	e.draftOrder(st.variant, 1, true)
	e.runPushJobs()
	assert.Len(t, f.web, 1)
	assert.Len(t, f.expo, 1)

	// A test push; then a browser that unsubscribed is forgotten.
	status, _ = e.do(owner, http.MethodPost, e.store("/push/test"), nil)
	require.Equal(t, http.StatusAccepted, status)
	f.gone = true
	e.runPushJobs()
	assert.Len(t, f.expo, 2, "the test reached the phone")
	status, devs = e.do(owner, http.MethodGet, e.store("/push/devices"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, devs["data"], 1, "the browser's subscription is gone")

	// Forced updates.
	_, err = e.owner.Exec(context.Background(), `INSERT INTO mobile_app_versions (platform, version, min_supported) VALUES ('ios', '1.1.0', true), ('ios', '1.2.0', false)`)
	require.NoError(t, err)
	status, v := e.do(plain(e.ownerID), http.MethodGet, "/public/v1/app/version?platform=ios&version=1.0.4", nil)
	require.Equal(t, http.StatusOK, status, "%v", v)
	assert.Equal(t, true, v["update_required"])
	assert.Equal(t, "1.2.0", v["latest_version"])
	status, v = e.do(plain(e.ownerID), http.MethodGet, "/public/v1/app/version?platform=ios&version=1.1.0", nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, v["update_required"])
	assert.Equal(t, true, v["update_available"])
	_ = bytes.MinRead
}
