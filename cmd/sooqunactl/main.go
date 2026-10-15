// Command sooqunactl is the ops CLI.
//
//	sooqunactl keys rotate        create a new OAuth signing key (keeps the previous one active)
//	sooqunactl keys list          list active signing keys
//	sooqunactl secret keyring     print a new ENCRYPTION_KEYS entry (prepend it to rotate)
//	sooqunactl secret hmac        print a new OAUTH_HMAC_SECRETS entry
//	sooqunactl search setup       create the search indexes and apply their settings
//	sooqunactl search reindex <store-handle|all>
//	                              rebuild a store's search documents now
//	sooqunactl localize seed <store-handle|all>
//	                              add default translations (policies, menus, theme text)
package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/sooquna/sooquna/internal/oauth"
	"github.com/sooquna/sooquna/internal/oauth/oauthdb"
	"github.com/sooquna/sooquna/internal/platform/config"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
)

const usage = "usage: sooqunactl keys rotate|list | secret keyring|hmac | search setup | search reindex <store-handle|all> | localize seed <store-handle|all>"

type cfg struct {
	PlatformDatabaseURL string `env:"DATABASE_PLATFORM_URL,required"`
	EncryptionKeys      string `env:"ENCRYPTION_KEYS,required"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sooqunactl:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) >= 2 && args[0] == "localize" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runLocalize(ctx, args)
	}
	if len(args) >= 2 && args[0] == "search" && (args[1] == "setup" || args[1] == "reindex") {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return runSearch(ctx, args)
	}
	if len(args) != 2 {
		return errors.New(usage)
	}
	switch args[0] + " " + args[1] {
	case "secret keyring":
		fmt.Println(crypto.GenerateKeyringSpec(time.Now().UTC().Format("k20060102")))
		return nil
	case "secret hmac":
		fmt.Println(base64.StdEncoding.EncodeToString(crypto.RandomBytes(32)))
		return nil
	case "keys rotate", "keys list":
	default:
		return errors.New(usage)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c, err := config.Load[cfg]()
	if err != nil {
		return err
	}
	keyring, err := crypto.ParseKeyring(c.EncryptionKeys)
	if err != nil {
		return err
	}
	pool, err := db.Connect(ctx, c.PlatformDatabaseURL, db.Options{})
	if err != nil {
		return err
	}
	defer pool.Close()

	if args[1] == "rotate" {
		km := oauth.NewKeyManager(pool, keyring, slog.New(slog.NewTextHandler(io.Discard, nil)))
		kid, err := km.Rotate(ctx)
		if err != nil {
			return err
		}
		fmt.Printf("new signing key %s is active; the previous key stays in JWKS until the next rotation\n", kid)
	}
	keys, err := oauthdb.New(pool).ListActiveSigningKeys(ctx)
	if err != nil {
		return err
	}
	for i, k := range keys {
		role := "verify"
		if i == 0 {
			role = "sign"
		}
		fmt.Printf("%-6s %s  %s  created %s\n", role, k.Kid, k.Alg, k.CreatedAt.Format(time.RFC3339))
	}
	return nil
}
