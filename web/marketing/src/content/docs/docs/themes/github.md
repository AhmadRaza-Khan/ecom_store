---
title: GitHub sync
description: Keep a Sooquna theme in step with a branch of a GitHub repository — pushes update the theme, admin changes are committed back, and conflicting edits go to a pull request.
updated: 2026-12-02
---

A theme can be connected to one branch of a GitHub repository, at its root or in a folder of a monorepo. From then on:

- **A push to the branch updates the theme**, usually within seconds.
- **Changes made in the admin are committed to the branch**: the theme editor, the code editor, the [CLI](/docs/themes/cli) and the Admin API all count. Edits made within a few seconds of each other become one commit, by the Sooquna app, with the changed files listed in the message.
- **The repository is the source of truth.** When the same file changed on both sides since they last agreed, the theme takes the repository's version and the admin's version goes to a new branch, `sooquna/conflict-<date>`, with a pull request against your branch. Nothing is lost: merge it, or close it.

Files that are identical on both sides are never a conflict, and a file changed back and forth on one side only is simply copied to the other.

## Before you start

You need the **Publish themes** permission in the store, and on GitHub, permission to install apps on the account or organization that owns the repository.

The Sooquna GitHub app asks for:

| Permission | Why |
| --- | --- |
| Contents: read and write | Read the theme, commit admin changes, create conflict branches |
| Pull requests: read and write | Open a pull request for conflicting changes |
| Metadata: read | List repositories and branches |

It only sees the repositories you give it, and you can change that list on GitHub at any time (**Settings › Applications › Sooquna › Configure**).

## Connect a theme

In **Storefront › Themes**, under **GitHub**, choose **Connect from GitHub**.

1. **Link a GitHub account.** The first time, choose **Install the app on GitHub**, pick the account or organization and the repositories, and GitHub sends you back to the admin. If the app is already installed (say, by a colleague in another store), choose **It's installed: sign in with GitHub** instead. Either way, Sooquna only links installations your GitHub user can see.
2. **Choose the repository, branch and folder.** Leave the folder empty when the theme's `layout/`, `sections/`, … are at the top of the repository; otherwise give its path, like `themes/my-theme`.
3. Choose what to do:
   - **Import the theme in this branch** adds it to your theme library as an unpublished theme, named after the repository and branch. The folder must contain `layout/theme.liquid`.
   - **Put one of my themes there** commits an existing theme to the branch (or folder), which must not contain theme files yet. To start a new repository this way, create it on GitHub with a README so the branch exists.

A theme is connected to one branch, and a branch folder to one theme. Two themes can share a repository in separate folders (for example `themes/summer` and `themes/winter`), or separate branches.

To connect a theme that's already in your library, open its **⋯** menu and choose **Connect to GitHub**.

## A typical workflow

Keep a `main` branch connected to the **live** theme and a `staging` branch connected to an **unpublished** copy:

1. Develop locally with `sooquna theme dev` (a development theme only you see).
2. Push to `staging`: the unpublished theme updates; preview it from **⋯ › Preview**.
3. Merge `staging` into `main`: the live theme updates.

Merchants can keep customizing in the theme editor at the same time: their changes (for example `templates/index.json` or `config/settings_data.json`) arrive in your branch as commits, so pull before you push.

To keep merchant settings out of version control instead, list them in `.sooqunaignore` (below): the admin then owns them.

## Ignoring files

Put a `.sooqunaignore` file at the top of the theme's folder. Each line is a glob, matched against theme paths:

```text
# Merchant settings stay in the admin.
config/settings_data.json
templates/*.json
```

Ignored files are neither imported nor committed back. Files outside the theme's folders (`README.md`, `package.json`, `src/`, `.github/`) are always left alone, so build tooling can live next to the theme. The same file works for `sooquna theme push` and `pull`.

## Files with errors

A pushed file the theme rejects (a Liquid syntax error, invalid JSON, a file that's too large) isn't applied: the theme keeps its previous version, and the connection shows the file and the error under **GitHub** in **Storefront › Themes**. Your branch is never reverted. Push a fix, and the next sync applies it.

Run `sooquna theme check` before pushing to catch most of these locally; in CI, the same command fails the build.

## Sync status

Each connected theme shows its repository and branch, when it last synced, and any errors. **Sync now** checks the branch straight away (pushes arrive by webhook within seconds, and every connection is also checked every few minutes in case one was missed).

A connection stops with an error when:

- the branch was deleted, or the app lost access to the repository: restore access on GitHub, then **Sync now**;
- the app was uninstalled or suspended on the account: the connection shows as disconnected until the app is back.

**Disconnect** stops syncing; the theme and the repository both stay as they are. Unlinking a GitHub account disconnects the themes connected through it.

## Limits

- Repositories whose file tree GitHub can't list in one request (very large monorepos) can't be connected: connect a smaller repository, or keep the theme in its own.
- Files larger than the theme limits (5 MB for text files, 20 MB for assets: see [directory structure](/docs/architecture/directory-structure)) are rejected like any other invalid file.
- Commits made by the Sooquna app are authored as the app; the audit log in **Settings › Activity** records each sync and who made the admin changes.
