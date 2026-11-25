// Command vapidkeys prints a new VAPID key pair for Web Push (specs-v2/44):
// set VAPID_PUBLIC_KEY and VAPID_PRIVATE_KEY on the api and worker. Keep the
// pair: browsers' subscriptions are tied to the public key.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
)

func main() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	priv, err := key.Bytes()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	pub, err := key.PublicKey.Bytes()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	enc := base64.RawURLEncoding
	fmt.Printf("VAPID_PUBLIC_KEY=%s\nVAPID_PRIVATE_KEY=%s\n", enc.EncodeToString(pub), enc.EncodeToString(priv))
}
