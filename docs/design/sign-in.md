# Sign-in: one way to prove who you are

Status: **approved 2026-12-15**; one OpenID Connect provider instead of
built-in Google and GitHub proposed 2026-12-27. Extends `memory-model.md`; the principals,
layers and access rules there are unchanged.

## 1. The problem

Every credential was an API key an operator minted and the user pasted twice:
into their agent's MCP config and into `/app`. The operator UI had its own
shared token. Three ways in, all copied by hand.

## 2. The model

There is one question, "which principal is calling?", and one answer: a row in
`api_keys`, here called a **credential**. What differs is how its secret is
carried.

| credential `kind` | created by | secret the caller holds | used at |
|---|---|---|---|
| `key` | the operator (CLI, `/admin`) | a `gk_` key, forever until revoked | `/v1`, `/mcp`, `/app` sign-in |
| `oauth` | the user, signing in from an MCP client | access token (1 h) + refresh token (30 d, rotated) | `/v1`, `/mcp` |
| `web` | the user, signing in from a browser | a session cookie (12 h) | `/app`, `/admin` |

Every secret has the `gk_` form and is stored only as its SHA-256. Tokens and
sessions live in `oauth_tokens`, each tied to its credential, so:

- `whoami` names the credential (`key_name` is the client's name, such as
  "Claude Code"), memories record it as their author key, and revoking it in
  `/admin` or the CLI ends every token and session under it at once, on every
  process (the existing `key:` announcement).
- A session or refresh token is refused as a bearer token, and a bearer token
  is refused as a session.
- Signing in to `/app` with a `gk_` key still works; it opens a session under
  that key.

## 3. Who may sign in: no self-registration

A person signs in with the one **OpenID Connect** provider the operator
configures. Nobody becomes a user by signing in.

- The operator creates the user, then links a sign-in to it:
  `ginkgod user link @ana oidc ana@acme.com`.
- The first sign-in whose **verified** email matches the link binds it to the
  account's stable id, the issuer and `sub`. From then on only that id matches,
  so a later change of email or a recycled address can't take the account over.
- An account that matches no link is refused, and nothing is stored.
- `ginkgod user operator @ana on` lets that user into `/admin` by signing in.
  `GINKGO_ADMIN_TOKEN` stays as the way in before any sign-in is configured.

Dynamic client registration (below) registers a program, such as an install
of Claude Code, never a person; a registered client gets nothing until a
linked user approves it.

## 4. MCP clients: OAuth 2.1

ginkgo is its own authorization server, following the MCP authorization spec:

1. `/mcp` answers 401 with `WWW-Authenticate: Bearer resource_metadata=…`.
2. `/.well-known/oauth-protected-resource` names ginkgo as the authorization
   server; `/.well-known/oauth-authorization-server` lists the endpoints.
3. The client registers at `/oauth/register` (RFC 7591): public clients only,
   redirect URIs `https://…` or loopback `http://localhost|127.0.0.1|[::1]`.
4. `/oauth/authorize` (PKCE S256 required) shows which program is asking,
   with a button to sign in. Signing in only says who the user is: then the
   user is asked, by name, whether to allow that program and where it will
   return, and answers with a same-origin POST to `/auth/consent` bound to a
   new flow for that browser. Registration is open, so without this question
   anyone could register a program and send a linked user a sign-in link that
   providers approve silently.
5. The client exchanges the one-time code (60 s) at `/oauth/token`, and later
   refreshes. A refresh token is single-use; presenting a used one revokes the
   whole credential, since one of the two holders is a thief.
6. Approving the same client again replaces its earlier credential.

The redirect back to the client carries `iss`. Loopback redirect URIs match on
scheme, host and path, any port (RFC 8252).

## 5. Browser flow

`/auth/oidc/start` records the sign-in in `sign_ins` (state, PKCE
verifier, nonce, what to do afterwards, 10 min) and ties it to the browser with
a `ginkgo_signin` cookie (`SameSite=Lax`, so it survives the provider's
redirect back). `/auth/oidc/callback` checks both, exchanges the code
with the provider over TLS, and then opens a session, enters `/admin`, or
asks for the OAuth approval (a `consent` flow in `sign_ins`, answered within
10 min), which issues the code.

ginkgo knows nothing about the provider beforehand, so:

- **Discovery.** The endpoints come from the issuer's discovery document
  (appended to the issuer's path), read when someone signs in and kept for an
  hour. Its `issuer` must equal the configured one, and every endpoint must be
  https. A provider that is down fails sign-ins with a 502; the server starts,
  and keys, sessions and tokens work. Redirects aren't followed.
- **Signature.** The ID token must be signed with RS256 by a key the provider
  publishes. The keys are read at each sign-in, so a rotated key needs no
  cache rule. `none`, HMAC and unknown `crit` headers are refused.
- **Claims.** `iss`, `aud`, `exp` and `nonce` are checked. `aud` may be a list
  if it holds ginkgo's client id and `azp` is ginkgo.
- **Client secret.** Sent in the form if the document lists
  `client_secret_post`, otherwise with HTTP Basic, the standard's default.

**An email whose verification isn't stated.** `email_verified` is optional in
OIDC, and some providers leave it out although they verify every address. By
default such an email is not trusted: the link stays unbound, the sign-in is
refused and the log says why. `GINKGO_OIDC_TRUST_EMAIL=true` is the operator
vouching for that provider's emails. It never overrides `email_verified:
false`, and it matters only until the link is bound. It is a setting and not
the default because, at a provider where people type in their own address,
anyone could claim a link that isn't bound yet.

**Issuer and subject.** A `sub` is unique only within its issuer, so
`subject` holds both, as `<issuer> <sub>`. Pointing ginkgo at another issuer
therefore matches no bound link, and the operator links again.

## 6. Configuration

Off unless configured: with no provider, nothing new is served and keys work as
before.

```text
GINKGO_PUBLIC_URL=https://memory.example.com    # issuer and redirect base; required with a provider
GINKGO_OIDC_ISSUER=https://id.example.com/realms/acme
GINKGO_OIDC_CLIENT_ID=…     GINKGO_OIDC_CLIENT_SECRET=…
GINKGO_OIDC_NAME=Acme SSO                       # the button's text; "single sign-on" if unset
GINKGO_OIDC_TRUST_EMAIL=false                   # see §5
```

The callback URL to register is `$GINKGO_PUBLIC_URL/auth/oidc/callback`.

## 7. Housekeeping

Expired tokens, codes and sign-ins, and clients registered a day ago that no
one approved, are deleted whenever a client registers or a token is issued, so
open registration can't grow the database without bound.

## 8. Data model

```
users           + operator boolean
user_identities(user_id, provider, hint, subject NULL, bound_at)   -- unique (provider, hint), (provider, subject)
                 -- provider: oidc; hint: the email; subject: issuer and sub
oauth_clients  (id, name, redirect_uris)
api_keys        + kind (key | oauth | web), client_id NULL; key_hash only for kind key
oauth_tokens   (token_hash, key_id, kind access | refresh | session, expires_at, used_at)
oauth_codes    (code_hash, client_id, user_id, redirect_uri, code_challenge, expires_at)
sign_ins       (state_hash, browser_hash, provider, verifier, nonce, purpose, request, expires_at)
```
