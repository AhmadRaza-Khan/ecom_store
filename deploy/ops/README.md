# Ops console: server side (spec 31)

The ops backend runs on the droplet but has **no public surface**:

| Port | Process | Bound to | Reached by |
|---|---|---|---|
| 443/80 | Caddy | public | merchants, buyers, the decoy routes |
| 22 | sshd | public, operator IPs only | `opsjump` (port forward only) |
| 7443 | ops-api | 127.0.0.1 | the desktop app's SSH forward, mTLS |
| 7480 | ops-decoy | 127.0.0.1 | Caddy, for ops-looking paths |

## Install

1. Build: `make build` (produces `bin/ops-api`, `bin/ops-decoy`, `bin/opsctl`), copy to `/opt/sooquna/bin`.
2. Migrate: `make migrate` (the ops tables are part of the platform migrations).
3. `sudo deploy/ops/setup.sh`: creates `sooquna-ops`, `sooquna-decoy` and `opsjump`, sshd drop-in,
   CA and server certificate in `/var/lib/sooquna-ops/tls`, systemd units, nftables, fail2ban, Caddy snippet.
4. `/etc/sooquna/ops-api.env` (0600, owner `sooquna-ops`): the platform's env (`DATABASE_URL`,
   `DATABASE_PLATFORM_URL`, `VALKEY_URL`, `ENCRYPTION_KEYS`, storage, `ACCOUNTS_URL`, `WEBAUTHN_RP_ID`) plus

   ```
   OPS_LISTEN=127.0.0.1:7443
   OPS_TLS_DIR=/var/lib/sooquna-ops/tls
   OPS_AUDIT_LOG=/var/log/sooquna-ops/audit.jsonl     # ship this file off-box (Vector/Promtail)
   OPS_EXPORT_DIR=/var/lib/sooquna-ops/exports
   OPS_RIVER_UI_URL=http://127.0.0.1:8090              # optional: riverui on loopback
   OPS_HELPDESK_URL=https://help.example.com/conversation/{ticket}
   ```
   ops-api refuses to start on a non-loopback `OPS_LISTEN`.
5. `/etc/sooquna/decoy.env`: only `DECOY_ALERT_WEBHOOK=https://hooks.slack.com/...`.

## Updating

The release workflow deploys the platform's containers, not the ops binaries: after a change under
`internal/ops` or `cmd/ops-*`, update them by hand (from the release's commit):

```sh
make build                                   # bin/ops-api, bin/ops-decoy, bin/opsctl
scp bin/ops-api bin/ops-decoy bin/opsctl deploy@IP:/tmp/
ssh deploy@IP 'sudo install -m 755 /tmp/ops-api /tmp/ops-decoy /tmp/opsctl /opt/sooquna/bin/ && \
  sudo systemctl restart sooquna-ops-api sooquna-ops-decoy && systemctl is-active sooquna-ops-api'
```

Run `make migrate` first only if the release's migrations haven't run yet (the release does it).

## First operator

On your machine the desktop app creates the device key and a CSR (`ops-desktop` → "Enroll this device").
Copy the CSR to the server, then:

```sh
sudo -u sooquna-ops env OPS_TLS_DIR=/var/lib/sooquna-ops/tls DATABASE_PLATFORM_URL=... \
  /opt/sooquna/bin/opsctl bootstrap --email you@sooquna.com --name "Your Name" --csr device.csr --out device.pem
```

It prints a one-time setup code. Import `device.pem` in the desktop app, add your SSH key
(`ssh-keygen -t ecdsa-sk -O resident -O verify-required`) to `/home/opsjump/.ssh/authorized_keys`
with the options in `sshd/authorized_keys.example`, connect, and register your security key with the code.
More operators and devices are added from the console (Operators); `opsctl approve-device` exists for
when no other superadmin is reachable.

## Interim: no security key yet

Spec 31 requires a USB security key (FIDO2) and an encrypted disk. Until the
keys are bought, both can be relaxed, explicitly:

| What | Setting | Effect |
|---|---|---|
| Sign in with a software key | `OPS_ALLOW_SOFTWARE_KEYS=true` in `/etc/sooquna/ops-api.env` | the app offers "use a software key on this computer" when registering; the key lives in the OS keychain |
| SSH tunnel with an ordinary key | an `ssh-ed25519` line in `/home/opsjump/.ssh/authorized_keys` (same options as the example) | the app's "SSH key" setting points at `~/.ssh/id_ed25519` |
| Laptop disk not encrypted | launch the app with `OPS_ALLOW_UNENCRYPTED_DISK=1` | runs with a red warning bar instead of refusing |

**Switching to security keys** (when they arrive):
1. `opsctl setup-code --email you@sooquna.com` and register the USB key in the app (both keys, one as spare).
2. `ssh-keygen -t ecdsa-sk -O resident -O verify-required`, replace the ed25519 line in opsjump's
   `authorized_keys` with the `sk-` key, and point the app's SSH key setting at it.
3. Remove `OPS_ALLOW_SOFTWARE_KEYS` and restart ops-api: software credentials stop working at once.
   Then `opsctl revoke-all-sessions` so no software-key session outlives the change.
4. Encrypt the laptop's disk and stop using `OPS_ALLOW_UNENCRYPTED_DISK`.

## Emergency

```sh
opsctl revoke-device <id>        # certificate refused within 15 s, sessions ended
opsctl revoke-all-sessions       # everyone signs in again
opsctl audit-verify              # hash chain check
```

## Acceptance checks

```sh
ss -tlnp | grep -E '7443|7480'                         # 127.0.0.1 only
nmap -Pn -p- <droplet-ip>                              # 22 (operator IPs), 80, 443 only
curl -s https://crt.sh/?q=%25.sooquna.com | grep -i ops # no ops certificate in CT logs
ssh -i key opsjump@host                                # refused: no shell
ssh -N -L 9999:127.0.0.1:5432 opsjump@host             # refused: only 7443 may be forwarded
curl -k https://127.0.0.1:7443/v1/device               # on the server: TLS handshake fails (no client cert)
```
