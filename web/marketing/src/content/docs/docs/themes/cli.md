---
title: Theme CLI
description: Build a Sooquna theme on your computer with the sooquna CLI — sign in, start from a library theme, see every save on your store, and push, pull, check and package themes.
updated: 2026-12-02
---

`sooquna` is a single program for Linux, macOS and Windows. It works on a store's themes with your own staff permissions: anything you can do in **Storefront › Themes**, it can do from a terminal.

## Install

On Linux and macOS:

```sh
curl -fsSL https://sooquna.com/cli/install.sh | sh
```

The script downloads the build for your computer from `https://sooquna.com/cli/latest/`, checks it against the release's `SHA256SUMS`, and installs `sooquna` in `~/.local/bin` (set `SOOQUNA_INSTALL_DIR` to put it elsewhere, or `SOOQUNA_VERSION=v2026.12.04` for a particular version).

On Windows, download `sooquna_windows_amd64.zip` (or `_arm64`) from `https://sooquna.com/cli/latest/` and put `sooquna.exe` in a folder on your `PATH`.

Each release's `SHA256SUMS` is signed. To verify it with [cosign](https://docs.sigstore.dev/cosign/):

```sh
cosign verify-blob SHA256SUMS --bundle SHA256SUMS.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp 'https://github.com/.+/.github/workflows/release.yml@refs/tags/v.+'
```

## Sign in

```sh
sooquna login
```

Your browser opens the Sooquna sign-in page; after you sign in, the CLI receives the sign-in on a one-time local address (`http://127.0.0.1:<port>/callback`) and keeps it in your system's keychain (Keychain on macOS, Credential Manager on Windows, the Secret Service on Linux; a file readable only by you where there is none). Sessions renew themselves; `sooquna logout` forgets the sign-in on this computer.

Every computer you sign in on is listed in admin under **Storefront › Themes › Building your own theme?**, where you can sign any of them out. Signing a computer out ends the CLI's access there and leaves your browser sessions alone.

## Pick the store

Commands that talk to a store take `--store` with the store's handle (the `your-store` in `your-store.sooquna.store`), or read it from `SOOQUNA_STORE`:

```sh
export SOOQUNA_STORE=your-store
```

You need to be the store's owner, a staff member, or a collaborator. Writing theme files needs the **Edit theme code** permission; publishing and deleting themes need **Publish themes**.

## Start a theme

```sh
sooquna theme init my-theme                       # a copy of Sahil
sooquna theme init my-theme --clone-library sufra # or sufra, anbar, dukkan
```

`init` writes the library theme's files into a new folder, with a `.sooqunaignore` file. It doesn't need a store or a sign-in.

## Develop with live reload

```sh
cd my-theme
sooquna theme dev
```

`theme dev`:

1. makes a **development theme** for this computer in the store ("Development (your-computer)"), or reuses it, and uploads the files that differ from it;
2. serves the store at `http://127.0.0.1:9292` (`--port` for another), showing your development theme with the store's real products, collections, pages and cart;
3. watches the folder: each save is uploaded within a fraction of a second, then open pages update — a CSS change swaps the stylesheet in place, anything else reloads the page;
4. prints the **preview link** (to share with someone else) and the **theme editor** link (to customize the development theme in admin).

```text
  Local:   http://127.0.0.1:9292
  Preview: https://your-store.sooquna.store/?preview_theme=…
  Editor:  https://admin.sooquna.com/editor/your-store/themes/…/customize

Watching /home/you/my-theme for changes (Ctrl+C to stop).

  ↑ assets/base.css
  synced in 140ms
```

Shoppers never see a development theme, and it can't be published: when the theme is ready, push it to an unpublished theme (below) and publish that. A store can have 20 development themes; delete old ones with `sooquna theme delete`.

A file with an error (a Liquid syntax error, an invalid schema, a template using a section that doesn't exist) isn't uploaded: `theme dev` shows the file, line and message, and the page keeps the last good version until you fix it.

## Push and pull

```sh
sooquna theme push --theme "Summer"            # to a theme, by name or id
sooquna theme push --unpublished               # as a new unpublished theme
sooquna theme push --theme live --allow-live   # the live theme: needs --allow-live
sooquna theme pull                             # the live theme into this folder
sooquna theme pull --theme "Summer" --clean
```

Both compare checksums and only transfer files that differ. A push uploads 50 files per request and sends layouts, templates and settings last, so the files they use are already there when they're checked.

| Flag | |
| --- | --- |
| `--theme id\|name\|live` | the theme to push to or pull from (`pull` defaults to the live theme) |
| `--unpublished` | push: upload the folder as a new unpublished theme |
| `--allow-live` | push: allow changing the live theme |
| `--only glob` | only these files (repeatable): `--only 'sections/*' --only assets/` |
| `--ignore glob` | skip these files (repeatable) |
| `--nodelete` | push: keep theme files that aren't in the folder (by default they're deleted) |
| `--clean` | pull: delete local theme files the theme doesn't have |
| `--path dir` | the theme folder (default: the current folder; it can also be given as the last argument) |

Globs match the path or the file name: `*.css`, `assets/*.js`, `sections/` (a folder), `templates/**/*.json` (any depth).

### .sooqunaignore

One glob per line, `#` for comments. Ignored files are never pushed, pulled, packaged or deleted:

```text
# notes and sources
*.md
assets/src/
```

Only theme files count: files outside the theme folders (`layout`, `templates`, `sections`, `blocks`, `snippets`, `custom_pages`, `assets`, `config`, `locales`, plus `theme.json`), hidden folders and `node_modules` are skipped anyway, so a `package.json` or `.git` folder next to your theme is fine.

## Check and package

```sh
sooquna theme check          # exits with status 1 when there are errors
sooquna theme package        # sahil-1.4.0.zip, from theme.json's name and version
```

`theme check` is the same [theme check](/docs/best-practices/theme-check) the platform runs on every save and upload, Liquid syntax included, so a folder that passes locally uploads cleanly. Run it in CI to keep a broken theme out of your main branch. `theme package` refuses a theme with errors and leaves out ignored files.

## Manage themes

```sh
sooquna theme list                       # id, role (main, unpublished, development), name
sooquna theme share   --theme "Summer"   # a preview link anyone can open, for a while
sooquna theme publish --theme "Summer"
sooquna theme delete  --theme "Development (old-laptop)"
```

## Other settings

| Variable | |
| --- | --- |
| `SOOQUNA_STORE` | the store, instead of `--store` |
| `SOOQUNA_API_URL`, `SOOQUNA_ACCOUNTS_URL`, `SOOQUNA_ADMIN_URL` | other Sooquna addresses (for platform development) |

## Troubleshooting

- **"not signed in: run sooquna login"** — the sign-in ended (signed out from admin, the password changed, or unused for a long time). Sign in again.
- **"you don't have access to the store"** — check the handle, and that your account is staff or a collaborator there.
- **"can't listen on 127.0.0.1:9292"** — another program uses the port: `sooquna theme dev --port 9393`.
- **"… is your live theme"** — pushing to the live theme changes the store for shoppers immediately; add `--allow-live` if that's what you want.
