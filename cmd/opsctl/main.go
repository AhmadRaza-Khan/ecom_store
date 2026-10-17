// Command opsctl administers the ops console from the server's shell
// (spec 31): the internal CA, the first superadmin and device, device
// approvals when no other superadmin is around, emergency revocation and
// audit verification. Everything it changes is written to the ops audit.
//
//	opsctl ca init [--force]                 create the CA and ops-api's server certificate
//	opsctl ca server-cert                    re-issue the server certificate
//	opsctl bootstrap --email E --name N --csr device.csr [--device-name D] [--out device.crt]
//	opsctl devices                           list devices
//	opsctl approve-device ID [--out device.crt]
//	opsctl add-device --email E --csr device.csr [--device-name D] [--out device.crt]
//	                                         enroll a device for an existing operator (lost laptop)
//	opsctl setup-code --email E              a new setup code to register a security key (lost key)
//	opsctl revoke-device ID                  revoke a device and end its sessions
//	opsctl revoke-all-sessions               end every operator session now
//	opsctl audit-verify                      check the audit hash chain
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/ops/opsapi"
	"github.com/sooquna/sooquna/internal/ops/pki"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "opsctl:", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

var (
	tlsDir   = env("OPS_TLS_DIR", ".secrets/ops")
	auditLog = env("OPS_AUDIT_LOG", ".data/ops/audit.jsonl")
	log      = slog.New(slog.NewTextHandler(os.Stderr, nil))
)

func usage() error {
	return errors.New("usage: opsctl ca init|ca server-cert|bootstrap|devices|approve-device|add-device|setup-code|revoke-device|revoke-all-sessions|audit-verify")
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usage()
	}
	if args[0] == "ca" {
		if len(args) < 2 {
			return usage()
		}
		return caCmd(args[1], args[2:])
	}
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_PLATFORM_URL"))
	if err != nil {
		return fmt.Errorf("DATABASE_PLATFORM_URL: %w", err)
	}
	defer pool.Close()
	audit, err := opsapi.NewAuditWriter(pool, auditLog, log)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	record := func(action, targetType, target string, details map[string]any) error {
		if details == nil {
			details = map[string]any{}
		}
		details["tool"], details["unix_user"], details["host"] = "opsctl", os.Getenv("USER"), host
		return audit.Write(ctx, opsapi.AuditEvent{Action: action, Outcome: "succeeded", TargetType: targetType, TargetID: target, Details: details})
	}
	switch args[0] {
	case "bootstrap":
		return bootstrap(ctx, pool, record, args[1:])
	case "devices":
		return devices(ctx, pool)
	case "approve-device":
		fs := flag.NewFlagSet("approve-device", flag.ExitOnError)
		out := fs.String("out", "", "write the certificate here (default: stdout)")
		_ = fs.Parse(args[1:])
		id, err := uuid.Parse(fs.Arg(0))
		if err != nil {
			return errors.New("approve-device needs the device id")
		}
		return approve(ctx, pool, record, id, *out)
	case "add-device":
		return addDevice(ctx, pool, record, args[1:])
	case "setup-code":
		fs := flag.NewFlagSet("setup-code", flag.ExitOnError)
		email := fs.String("email", "", "operator email")
		_ = fs.Parse(args[1:])
		id, err := operatorID(ctx, pool, *email)
		if err != nil {
			return err
		}
		if err := record("operators.setup_code", "operator", id.String(), nil); err != nil {
			return err
		}
		code, err := opsapi.IssueSetupCode(ctx, pool, id)
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "Setup code for %s (valid 24 hours, shown once):\n\n    %s\n\n", *email, code)
		return nil
	case "revoke-device":
		id, err := uuid.Parse(argAt(args, 1))
		if err != nil {
			return errors.New("revoke-device needs the device id")
		}
		if err := record("devices.revoke", "device", id.String(), nil); err != nil {
			return err
		}
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `UPDATE ops_devices SET status = 'revoked', revoked_at = now(), version = version + 1
				WHERE id = $1 AND status IN ('active', 'pending')`, id)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errors.New("no active or pending device with that id")
			}
			_, err = tx.Exec(ctx, `UPDATE ops_sessions SET revoked_at = now() WHERE device_id = $1 AND revoked_at IS NULL`, id)
			fmt.Println("revoked; ops-api refuses its certificate within 15 seconds")
			return err
		})
	case "revoke-all-sessions":
		if err := record("auth.revoke_all", "session", "*", nil); err != nil {
			return err
		}
		tag, err := pool.Exec(ctx, `UPDATE ops_sessions SET revoked_at = now() WHERE revoked_at IS NULL`)
		if err == nil {
			fmt.Printf("ended %d sessions\n", tag.RowsAffected())
		}
		return err
	case "audit-verify":
		broken, n, err := audit.Verify(ctx)
		if err != nil {
			return err
		}
		if broken != 0 {
			return fmt.Errorf("audit chain BROKEN at seq %d (after %d intact rows)", broken, n)
		}
		fmt.Printf("audit chain intact: %d rows\n", n)
		return nil
	}
	return usage()
}

func argAt(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

func caCmd(sub string, args []string) error {
	switch sub {
	case "init":
		fs := flag.NewFlagSet("ca init", flag.ExitOnError)
		force := fs.Bool("force", false, "replace an existing CA (every device must be re-enrolled)")
		_ = fs.Parse(args)
		if _, err := os.Stat(filepath.Join(tlsDir, "ca.key")); err == nil && !*force {
			return errors.New("a CA already exists in " + tlsDir + " (--force replaces it and invalidates every device)")
		}
		ca, key, err := pki.NewCA("Sooquna ops CA")
		if err != nil {
			return err
		}
		crt, srvKey, err := ca.ServerCert()
		if err != nil {
			return err
		}
		if err := pki.WriteFiles(tlsDir, map[string][]byte{"ca.crt": ca.PEM, "ca.key": key, "server.crt": crt, "server.key": srvKey}); err != nil {
			return err
		}
		fmt.Println("CA and server certificate written to", tlsDir)
		return nil
	case "server-cert":
		ca, err := pki.LoadCA(tlsDir)
		if err != nil {
			return err
		}
		crt, key, err := ca.ServerCert()
		if err != nil {
			return err
		}
		if err := pki.WriteFiles(tlsDir, map[string][]byte{"server.crt": crt, "server.key": key}); err != nil {
			return err
		}
		fmt.Println("server certificate re-issued; restart ops-api")
		return nil
	}
	return usage()
}

// bootstrap creates the first superadmin with their device; it refuses once
// any operator exists (use the console after that).
func bootstrap(ctx context.Context, pool *pgxpool.Pool, record func(string, string, string, map[string]any) error, args []string) error {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	email := fs.String("email", "", "operator email")
	name := fs.String("name", "", "operator name")
	csrPath := fs.String("csr", "", "the device's certificate request (from the desktop app)")
	devName := fs.String("device-name", "First device", "device name")
	out := fs.String("out", "", "write the device certificate here (default: stdout)")
	_ = fs.Parse(args)
	csrPEM, err := os.ReadFile(*csrPath)
	if err != nil {
		return fmt.Errorf("--csr: %w", err)
	}
	ca, err := pki.LoadCA(tlsDir)
	if err != nil {
		return fmt.Errorf("run `opsctl ca init` first: %w", err)
	}
	var code, certPEM string
	var userID, deviceID uuid.UUID
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ops_users`).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return errors.New("operators already exist: add more from the console (Operators)")
		}
		var err error
		if userID, code, err = opsapi.CreateOperator(ctx, tx, *email, *name, "superadmin", nil); err != nil {
			return err
		}
		if deviceID, _, err = opsapi.RequestDevice(ctx, tx, userID, *devName, "", string(csrPEM)); err != nil {
			return err
		}
		certPEM, err = signDevice(ctx, tx, ca, deviceID)
		return err
	})
	if err != nil {
		return err
	}
	if err := record("operators.bootstrap", "operator", userID.String(), map[string]any{"email": *email, "device_id": deviceID}); err != nil {
		return err
	}
	if err := writeCert(*out, certPEM, ca); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "\nSuperadmin %s created. Setup code (valid 24 hours, shown once):\n\n    %s\n\n", *email, code)
	fmt.Fprintln(os.Stderr, "Import the certificate in the desktop app, then register your security key with this code.")
	return nil
}

func operatorID(ctx context.Context, pool *pgxpool.Pool, email string) (uuid.UUID, error) {
	var id uuid.UUID
	err := pool.QueryRow(ctx, `SELECT id FROM ops_users WHERE email = lower($1) AND status <> 'disabled'`, strings.TrimSpace(email)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return id, errors.New("no active operator with that --email")
	}
	return id, err
}

// addDevice enrolls a device for an existing operator from the server's
// shell: the recovery path when no other superadmin can approve it.
func addDevice(ctx context.Context, pool *pgxpool.Pool, record func(string, string, string, map[string]any) error, args []string) error {
	fs := flag.NewFlagSet("add-device", flag.ExitOnError)
	email := fs.String("email", "", "operator email")
	csrPath := fs.String("csr", "", "the device's certificate request (from the desktop app)")
	devName := fs.String("device-name", "Ops device", "device name")
	out := fs.String("out", "", "write the device certificate here (default: stdout)")
	_ = fs.Parse(args)
	csrPEM, err := os.ReadFile(filepath.Clean(*csrPath))
	if err != nil {
		return fmt.Errorf("--csr: %w", err)
	}
	ca, err := pki.LoadCA(tlsDir)
	if err != nil {
		return err
	}
	userID, err := operatorID(ctx, pool, *email)
	if err != nil {
		return err
	}
	var certPEM string
	var deviceID uuid.UUID
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		if deviceID, _, err = opsapi.RequestDevice(ctx, tx, userID, *devName, "", string(csrPEM)); err != nil {
			return err
		}
		certPEM, err = signDevice(ctx, tx, ca, deviceID)
		return err
	}); err != nil {
		return err
	}
	if err := record("devices.approve", "device", deviceID.String(), map[string]any{"operator": *email, "via": "add-device"}); err != nil {
		return err
	}
	return writeCert(*out, certPEM, ca)
}

func signDevice(ctx context.Context, tx pgx.Tx, ca *pki.CA, id uuid.UUID) (string, error) {
	var csrPEM string
	if err := tx.QueryRow(ctx, `SELECT csr_pem FROM ops_devices WHERE id = $1 AND status = 'pending' FOR UPDATE`, id).Scan(&csrPEM); err != nil {
		return "", errors.New("no pending device with that id")
	}
	csr, err := pki.ParseCSR([]byte(csrPEM))
	if err != nil {
		return "", err
	}
	cert, serial, notAfter, err := ca.SignClient(csr, id.String(), time.Now())
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE ops_devices SET status = 'active', client_cert_serial = $2, cert_not_after = $3, enrolled_at = now(),
		version = version + 1 WHERE id = $1`, id, serial, notAfter)
	return string(cert), err
}

func approve(ctx context.Context, pool *pgxpool.Pool, record func(string, string, string, map[string]any) error, id uuid.UUID, out string) error {
	ca, err := pki.LoadCA(tlsDir)
	if err != nil {
		return err
	}
	if err := record("devices.approve", "device", id.String(), nil); err != nil {
		return err
	}
	var cert string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		cert, err = signDevice(ctx, tx, ca, id)
		return err
	}); err != nil {
		return err
	}
	return writeCert(out, cert, ca)
}

// writeCert writes the device certificate followed by the CA (one bundle
// the desktop app imports).
func writeCert(path, cert string, ca *pki.CA) error {
	bundle := cert + string(ca.PEM)
	if path == "" {
		fmt.Print(bundle)
		return nil
	}
	return os.WriteFile(path, []byte(bundle), 0o600)
}

func devices(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `SELECT d.id, u.email::text, d.name, d.status, coalesce(d.cert_not_after::text, ''), coalesce(d.last_seen_at::text, '')
		FROM ops_devices d JOIN ops_users u ON u.id = d.ops_user_id ORDER BY d.requested_at`)
	if err != nil {
		return err
	}
	defer rows.Close()
	tw := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tOPERATOR\tNAME\tSTATUS\tCERT UNTIL\tLAST SEEN")
	for rows.Next() {
		var id, email, name, status, until, seen string
		if err := rows.Scan(&id, &email, &name, &status, &until, &seen); err != nil {
			return err
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", id, email, name, status, until, seen)
	}
	return tw.Flush()
}
