# GitHub App Registration & Configuration Guide (AKES Native GitHub Integration)

This document lists exactly what to register on GitHub and which values to enter in AKES
afterwards. **No private key is required.** Webhooks stay disabled.

## 1. Register the OAuth App (required — this is what AKES actually uses)

AKES connects accounts via **OAuth Device Flow** (works on macOS, Windows, Linux/ARM64,
headless servers, and Tauri Desktop — no callback URL, no client secret) and optionally via
the confidential **web flow** for browser deployments.

> GitHub UI note: device-flow-capable credentials come from a **GitHub App**'s "Client ID"
> (user access tokens), or from a classic **OAuth App**. Both work with the endpoints below.

1. Go to **https://github.com/settings/developers** → *New GitHub App* (or *New OAuth App* for the classic flow).
2. Fill in:
   | Field | Value |
   |---|---|
   | GitHub App name | `AKES` |
   | Homepage URL | `https://apps.avpdev.com` |
   | Callback URL | `https://<your-akes-host>/api/github/web/callback` *(only needed for the optional web flow; for desktop/headless-only use you may enter the homepage URL — the device flow never redirects)* |
   | Webhook | **Disable** (uncheck *Active*) |
3. **Permissions (minimum for implemented features):**

   | Permission | Access | Used for |
   |---|---|---|
   | Repository permissions → Contents | Read & write | clone, pull, push, branches, worktrees |
   | Repository permissions → Metadata | Read-only | repository browser, fork status (mandatory, auto-set) |
   | Repository permissions → Pull requests | Read & write | PR listing/creation from AKES (existing feature) |
   | Organization permissions → Members | Read-only | listing org repositories where authorized (optional; omit if you only need personal repos) |

   No Administration, no Webhooks, no Secrets, no Keys permissions.
4. "Where can this installation be installed?" → *Any account* (or *Only on this account* for personal use).
5. Do **not** generate a private key (`*.pem`) — nothing in this implementation uses it.
6. After creation, note these values:

   | Value shown by GitHub | Where it goes in AKES |
   |---|---|
   | **Client ID** (App's client ID, looks like `Iv1.xxxx` or `Ov23li…`) | AKES → Admin → GitHub App configuration → *Client ID* (`github.client_id`) |
   | **Client secret** (click *Generate a new client secret*) | only for the optional web flow: Admin → *Client secret* (or env `AKES_GITHUB_CLIENT_SECRET` referenced by `github.client_secret_env`) |
   | **App ID** (numeric) | informational only — record it, AKES does not require it |

7. The Device Flow uses the same **Client ID**. No secret is sent for device-flow grants or
   GitHub-App-style token refresh.

## 2. Enter the values in AKES

Admin → **Settings → System (admin panel) → GitHub App configuration**, or equivalently in
`akes.yaml`:

```yaml
github:
  api_base_url: https://api.github.com
  oauth_base_url: https://github.com     # default; override only for GHES
  client_id: <Client ID from step 1>     # used by both device and web flow
  client_secret_env: <NAME_OF_ENV_VAR>   # web flow only; omit for device-only
  default_visibility: private
```

- `github.client_secret` (plain value) also exists for setups without env management —
  prefer the `_env` variant on servers.
- Restart AKES (or save via the admin UI, which applies immediately).
- A valid Client ID is required for Device Flow. AKES does not include a shared/default OAuth Client ID; without one, code issuance is disabled and the UI points to this configuration step.

## 3. Connect an account

1. AKES → **Projects → GitHub → Connect GitHub**.
2. AKES shows a one-time **user code** and https://github.com/login/device.
3. Open the URL on any device, enter the code, authorize the `AKES` app.
4. AKES polls automatically and stores the account (tokens vault-sealed). Expiring tokens
   refresh transparently; when GitHub revokes access the account switches to
   *re-authorization required* and you repeat step 1–4.

If AKES does not show a user code, confirm **Enable Device Flow** is checked in the GitHub App settings and that its **Client ID** was saved in AKES Admin. The Device Flow status line displays GitHub's exact authorization error when GitHub rejects the request.

Multiple GitHub accounts per user are supported — repeat the connect flow for each account
and pick the account when cloning.

## 4. Which flow applies where

| Deployment | Flow |
|---|---|
| Tauri Desktop (macOS/Windows/Linux) | Device Flow (default) |
| Headless server / ARM64 | Device Flow (default) |
| Browser (public URL, multi-user) | Device Flow, or Web Flow if `client_secret` is configured |
| GitHub Enterprise Server | set `oauth_base_url` + `api_base_url` to your GHES host |

### Token host restriction (security)

AKES sends the connected account's GitHub token as an `Authorization` header **only** to
`github.com` and to the host explicitly configured via `github.api_base_url` /
`github.oauth_base_url` (i.e. your GHES host). A repository `origin` pointing at any other
server — including look-alike hosts like `github.com.attacker.example` — never receives the
token; git operations against such remotes run unauthenticated (and fail for private repos).
This is enforced in `internal/git` (`SetTrustedTokenHosts`) and covered by regression tests.

## 5. Values you must provide after registering

| # | Value | Required |
|---|---|---|
| 1 | Client ID | **yes** (all flows) |
| 2 | Client secret | only for the optional web flow |
| 3 | App ID | no (record only) |
| 4 | Private key | **never required** |

## 6. Without GitHub credentials

Everything except the GitHub-connected features keeps working: local project registration,
branching, worktrees, agent execution, tasks. Cloning **public** repositories also works
without connecting an account (anonymous HTTPS clone); private repos require a connected
account.
