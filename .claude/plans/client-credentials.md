> [!NOTE]
> Last revision: 2026-12-08 — steps 1 and 2 committed on `feat/client-auth-context` (3 commits), no PR yet. Steps 7 (server cookie
> authenticator) and 8 (authorization code example) committed, then step 9 (client cookie
> writer + session login source): 6 commits on the branch. Added step 10 (go-swagger client generation).
> PR [#570](https://github.com/go-openapi/runtime/pull/570) merged 2026-12-08, not released yet; go-swagger work is the next round.

# Client credentials

## Summary

Give the client a way to fetch credentials per request, with the request context, and to cache and refresh
them, without breaking `runtime.ClientAuthInfoWriter`, `runtime.ClientRequest` or the go-swagger generated
signatures. The working name is "credentials helper"; the API sketch lives in
[client-credentials-api.md](client-credentials-api.md).

The pattern to copy already exists in the repo: `ContextualTransport` extends `ClientTransport` with an optional
interface that `Runtime` type-asserts. We do the same for the auth writer.

Several issues tagged "auth" are server-side. This plan sorts them first, so we fix the client gaps here and send
the server gaps to their own items.

## Context

### What the client has today

* `runtime.ClientAuthInfoWriter.AuthenticateRequest(ClientRequest, strfmt.Registry) error`. No context.
* `client.BasicAuth`, `APIKeyAuth`, `BearerToken`, `Compose`, `PassThroughAuth`. All take static strings, fixed
  when the writer is built.
* `Runtime.DefaultAuthentication`, used when the operation has no `AuthInfo`, and skipped when the request already
  carries an `Authorization` header (`client/runtime.go:485`).
* The generated `XxxContext(ctx, params, authInfo, opts...)` methods call `SubmitContext`. `ctx` reaches
  `Request.buildBufferedRequest` / `buildStreamingRequest` (`client/internal/request/request.go:421,466`), but
  `AuthenticateRequest` is called without it (`:443`, `:586`).
* Credential names are recorded on the request context (`credentials.go`) so the redirect policy strips them on a
  cross-host redirect. Any new mechanism must go through `recordCredentials` to keep this.

### Defects found while reading

1. `client.APIKeyAuth(name, "cookie", v)` returns `nil`. `prepareRequest` then treats the operation as having no
   auth and silently uses `DefaultAuthentication`, or nothing. Any other `in` value does the same.
2. `client.Compose` calls each writer with a `nil` registry (`client/auth_info.go:60`) and drops the one it got.
3. Users who refresh tokens today (#2175) call `a.creds()` when they build the call, so the token is read before
   the request exists and outside its context. Nothing in the runtime helps them cache, refresh, or share one
   refresh between goroutines.

### Issues, sorted

| Issue | Side | What it asks | Where it goes |
|-------|------|--------------|---------------|
| [#2175] refresh token example | client | cache + refresh a bearer token | this plan, step 2 |
| [#2891] OAuth2 client credentials | client (and Swagger UI) | client-credentials flow | step 2 via token source adapter; UI part ⛔ here |
| [#2521], [#2243] how to use bearer / basic | client | docs | step 4 |
| [#3111] cookie session or bearer | server, partly client | accept a cookie or a bearer token | client cookie: step 1; server: step 5 |
| [#2070] context in authenticator | **server** | `BasicAuthenticatorCtx` etc. in the generated API | step 5 — runtime has the `*Ctx` funcs already; the gap is in go-swagger's `builder.gotmpl` |
| [#2647] `WWW-Authenticate` on 401 | server | RFC 6750 §3 header | step 5 |
| [#1687] AND order of security reqs | server | ordered evaluation | out of scope (needs ordered maps in `spec`) |
| [#2877] mTLS per operation | server | per-route client-cert check | out of scope |

[#2175]: https://github.com/go-swagger/go-swagger/issues/2175
[#2891]: https://github.com/go-swagger/go-swagger/issues/2891
[#2521]: https://github.com/go-swagger/go-swagger/issues/2521
[#2243]: https://github.com/go-swagger/go-swagger/issues/2243
[#3111]: https://github.com/go-swagger/go-swagger/issues/3111
[#2070]: https://github.com/go-swagger/go-swagger/issues/2070
[#2647]: https://github.com/go-swagger/go-swagger/issues/2647
[#1687]: https://github.com/go-swagger/go-swagger/issues/1687
[#2877]: https://github.com/go-swagger/go-swagger/issues/2877

Note: #2070 is about the server even though its title says "authenticator". If you meant a client-side context, the
client gap is real too (see step 1), but no issue asks for it explicitly.

### Compatibility constraints

* `ClientRequest` is a public interface with outside implementers (`runtime.TestClientRequest`, user mocks). Adding
  `GetContext()` to it breaks them. ⛔
* `ClientAuthInfoWriter` is implemented by users and by generated code. Adding a method breaks them. ⛔
* Adding a field to `Runtime` or `ClientOperation` is safe (keyed literals everywhere in generated code).
* Changing what `APIKeyAuth` returns for `in: cookie` changes behaviour, but today's behaviour is a silent auth
  bypass. Fixing it is a bug fix.
* No new dependency in the root module. In particular, no `golang.org/x/oauth2`: we adapt to it with a function.

## Trajectory

1. ✅ Context reaches the auth writer (no breaking change)
   > Mirror `ContextualTransport`: an optional interface, type-asserted by the runtime.

   * `runtime.ClientAuthInfoWriterContext` with `AuthenticateRequestContext(ctx, ClientRequest, strfmt.Registry)`
   * `runtime.ClientAuthInfoWriterContextFunc`, implementing both interfaces (the plain method uses
     `context.Background()`)
   * `Request.buildBufferedRequest` / `applyAuthWithBodyCopy` pass the derived request ctx (timeout included)
   * `Compose` and the `DefaultAuthentication` wrapper forward the context when the inner writer supports it
   * fix: `Compose` forwards the registry
   * fix: `APIKeyAuth` supports `in: cookie`, and returns a writer that fails at request time for an unknown `in` ✅ decided

2. ✅ Credentials helper, in `client/credentials`
   > Lazy, cached, refreshed credentials behind a small interface. The writer is built once and shared by all
   > calls; it fetches at request time with the request context.

   * `credentials.Source[T]` (sketch in the API doc): returns a value plus an expiry
   * `credentials.Cache[T]`: caches until `expiry - leeway`, one refresh at a time
     (single-flight), a refresh error does not poison the cache
   * writers built on top: `credentials.Bearer`, `credentials.Basic`, `credentials.APIKey`
   * generic `T`, concrete writers ✅ decided
   * a doc example adapting `oauth2.TokenSource` and `clientcredentials.Config` (example module only, #2891)

3. ⛔ Retry once on 401 — deferred to the v2 auth middleware (decided 2026-12-08)
   > Needed for revoked tokens: the cache thinks the token is valid, the server does not.

   * `Runtime` field, opt-in; invalidate the cache and resend once
   * only for replayable bodies (`r.buf`); streaming bodies return the 401 as today

4. 📝 Docs and examples [📚]
   * doc-site page on client auth: static, per-call, default, composed, credentials helper, `oauth2.Transport` as
     `Runtime.Transport` (works today, nobody knows)
   * answer #2175, #2521, #2243, #2891 with links

5. 🔍 Server-side follow-ups (separate plan when picked up)
   * #2070: go-swagger `builder.gotmpl` exposes the `*Ctx` authenticators; runtime has nothing to add
   * #3111: moved to step 7
   * #2647: let an authenticator set `WWW-Authenticate` on the 401 response

7. ✅ Server cookie authenticator (#3111), pulled forward from step 5
   > `security.APIKeyAuth[Ctx]` panics on `in: cookie` today, so accepting it is additive.

   * `security.APIKeyAuth` / `APIKeyAuthCtx` read `r.Cookie(name)` for `in: cookie`
   * an OAS2 spec cannot declare `in: cookie` (the 2.0 schema allows `header` and `query` only). The doc recipe for
     "cookie or bearer" overrides go-swagger's `APIKeyAuthenticator` hook to try the header, then the cookie.
     No combinator in the API for now.

8. ✅ OAuth2 authorization code flow, as an example only [📚]
   > Not a standard helper yet. Shows that `Source[Token]` composes: the first call returns the token from the code
   > exchange, later calls delegate to `RefreshToken`.

   * stdlib only: PKCE S256 (RFC 7636), loopback redirect on `127.0.0.1:0` (RFC 8252), `state` check
   * own example command `docs/examples/client/authcode`, with a test that plays the browser against a fake
     authorization server

9. ✅ Client session cookies (#3111 client side)
   > "cookie authenticator" meant a client-side injector. Step 7 stays: it is the server half the custom
   > authenticator recipe builds on.

   * `credentials.Cookies(*Cache[[]*http.Cookie])` writer
   * `credentials.SessionCookies(SessionConfig)` source: login request, keep named cookies, no redirects,
     expiry = earliest `Max-Age` / `Expires`

10. 📝 go-swagger client generation
    > Generated clients already benefit with no template change. Templates can remove boilerplate; per-operation
    > selection of credentials needs a runtime hook. Assessment in the appendix below.

    1. 📝 Now: release runtime, update go-swagger client docs, answer the issues. No template change.
    2. 🔍 Next, opt-in: generated `client/auth.go` from `securityDefinitions` (constants + per-scheme helpers),
       and the CLI template uses `ClientCredentials` when given a client id and secret
    3. 🔍 Later, with the v2 client middleware: `ClientOperation.Security` filled by the template, credentials
       chosen per operation by the runtime. Needs its own design round (scopes, AND/OR order).

6. v2 alignment
   * fold `ClientAuthInfoWriterContext` into `ClientAuthInfoWriter`, delete the plain variant
   * the credentials helper becomes the source for the auth middleware (roadmap "Middleware-centric client", Phase 4)

## Actions

1. 📝 Release the runtime (PR [#570](https://github.com/go-openapi/runtime/pull/570) merged 2026-12-08)
2. 📝 Step 10.1: after release, a go-swagger docs PR pointing to the runtime client auth page
3. 📝 Step 4 remainder [📚]: answer #2175, #2521, #2243, #2891 with links to the doc page once released
4. 🔍 Close the go-swagger issues the release fixes (#2891 client side, #2175, #3111)
5. 🔍 Step 10.2: decide the generation option name and the minimum runtime check; then a go-swagger PR
6. 🔍 Step 5 (rest), its own plan; one go-swagger PR for #2070
7. ⛔ Step 3 (401 retry): moved to v2 auth middleware

## Appendix: go-swagger client generation (assessment 2026-12-08)

### What works without a template change

* Every generated `XxxContext(ctx, params, authInfo, opts...)` calls `SubmitContext`; `Xxx` calls `XxxContext`.
  The writer gets the request ctx, so a `credentials.Cache` fetches with the caller's deadline.
* `authInfo` stays a `runtime.ClientAuthInfoWriter`. The `credentials.*` writers implement both interfaces.
* A nil `authInfo` falls back to `DefaultAuthentication`: set it once to `credentials.OAuth2(cache)` and pass `nil`.
* So the client half of #2175, #2891, #2521, #2243 and #3111 needs only a runtime bump and docs.

### Step 10.2: generated helpers from `securityDefinitions` (opt-in)

* `client/auth.go`: scheme names, `tokenUrl` / `authorizationUrl`, scopes as typed constants
* `apiKey` scheme → `XTokenAuth(c *credentials.Cache[string])` wrapping `credentials.APIKey(name, in, c)`; name and
  `in` come from the spec, so users cannot mistype them (a mistyped `in` was the silent auth bypass we fixed)
* OAuth2 `application` flow → `<Scheme>ClientCredentials(clientID, secret string, scopes ...Scope)`, `TokenURL` from
  the spec but overridable (specs often hard-code the production URL)
* OAuth2 `accessCode` → constants only; no runtime helper yet
* CLI template (`cli/cli.gotmpl`): today OAuth2 is a static `--oauth2-token`; add `--client-id` / `--client-secret`
  → `ClientCredentials`. `apiKey` with `in: cookie` used to give a nil writer inside `Compose`; it works now.
* Keep `NewClientWithBasicAuth` / `NewClientWithBearerToken`; maybe add `NewClientWithAuth(host, basePath, scheme,
  auth runtime.ClientAuthInfoWriter)`

### Step 10.3: credentials chosen per operation

* Gap: `.Authorized` only adds the `authInfo` parameter, and `DefaultAuthentication` applies one writer to all
  operations. With mixed schemes the caller must know each operation's security requirements.
* Runtime hook (additive): `ClientOperation.Security` (OR of ANDs, with scopes), filled by a one-line template
  change; a `Runtime` field mapping scheme names to writers; `prepareRequest` picks the first requirement whose
  schemes are all configured and composes them. An explicit `authInfo` still wins.
* Fits the v2 auth middleware (same place as the deferred 401 retry).
* ❌ OAuth2 scopes differ per requirement: one cache per scope set. ❌ AND/OR evaluation order (#1687 on the server).

### Not generated

* Cookie sessions: Swagger 2.0 cannot declare them, and the login request is specific to each API. Users wire
  `SessionCookies` themselves.
* The authorization code flow: it needs a browser and token storage, which belong in the application.

### Constraints

* Any generated reference to `client/credentials` raises the minimum runtime version: gate step 10.2 behind a
  generation option, or emit it only when `securityDefinitions` is non-empty and the target runtime is new enough.
* Generated method signatures stay the same.
* #2070 (server builder template, `*Ctx` authenticators) is a separate go-swagger PR (step 5).

## Achievements

### Step 1 (2026-12-08, commits `2859e4b` cookie, `ab25281` context) ⭐⭐

* ✅ `runtime.ClientAuthInfoWriterContext` + `ClientAuthInfoWriterContextFunc` (`client_auth_info.go`)
* ✅ `request.Authenticate` dispatch helper (`client/internal/request/authenticate.go`); buffered and streaming flows
  and the `DefaultAuthentication` wrapper pass the derived request ctx (timeout included)
* ✅ `Compose` forwards ctx and registry; now returns a `ClientAuthInfoWriterContextFunc` (still typed as the interface)
* ✅ `APIKeyAuth`: `in` is case-insensitive; `cookie` appends to the `Cookie` header, validated with `http.Cookie.Valid`;
  unknown `in` or invalid cookie fails at request time
* ✅ tests: unit + end-to-end through `SubmitContext` (no body, buffered, multipart, deadline, auth error, cookie);
  all modules pass with `-race`; lint clean
* ✅ docs: `usage/client/auth.md` (cookie, `Compose` ctx, new "Using the request context" section) +
  `contextAuth` snippet

## Appendix: risks

* ❌ Step 1 lets a writer do network I/O inside `BuildHTTPContext`. The request timeout already covers that ctx, so
  a slow token endpoint eats into the request budget. Document it; do not add a second timeout.
* ❌ `applyAuthWithBodyCopy` installs a lazy body copy. A credentials fetch must not read the body; nothing to do,
  but keep it in mind for signers (HMAC, sigv4) that do.
* ❌ The `DefaultAuthentication` skip rule looks only at `Authorization`. With a cookie or API key default it still
  applies on top of a per-call bearer. Unchanged by this plan; worth a doc line.

### Step 2 (2026-12-08, commit `cf8a36b`) ⭐⭐

* ✅ `credentials.Cache[T]`: expiry with leeway, single-flight, waiters retry when the leader's ctx ended, panic in
  the source releases waiters; timing tests use `testing/synctest`
* ✅ writers `Bearer`, `APIKey`, `Basic` (delegating to `client.*`), `OAuth2` (normalizes "bearer")
* ✅ `ClientCredentials`, `RefreshToken` (rotation + `OnRotate`), shared token endpoint: auto-detected auth style,
  1 MiB cap, JSON or form responses, `*TokenError`
* ✅ end-to-end through `client.Runtime`: 3 calls, 1 token fetch; package coverage 97%
* ✅ docs: "Credentials that expire" section, three new snippets, HMAC example rotates its key via `Cache[hmacKey]`,
  note on what a signer can see
* ⛔ HMAC signer helper: deferred to v2 middleware (needs the final `*http.Request`)

### Step 7 (2026-12-08, commit `5acbb60`) ⭐⭐

* ✅ `security.APIKeyAuth` / `APIKeyAuthCtx` accept `in: cookie`; the `in` switch moved to `apiKeyGetter`
* ✅ docs: server security page, `apiKeyAuthCookie` and `cookieOrBearer` snippets (wraps go-swagger's
  `APIKeyAuthenticator` hook: header first, then cookie)

### Step 8 (2026-12-08, commit `3e55e9e`) ⭐⭐

* ✅ `docs/examples/client/authcode`: `Login` (PKCE S256, loopback redirect, `state`), first-then-refresh source
* ✅ test drives the flow against a fake authorization server (PKCE checked, refresh grant, forged state, ctx done)
* ❌ hand-rolled exchange duplicates the unexported token endpoint code (no auth-style detection, no `*TokenError`).
  If the flow becomes a helper, it should reuse `tokenEndpoint`.

### Step 9 (2026-12-08, commit `3f6948e`) ⭐⭐

* ✅ `Cookies` writer reuses `client.APIKeyAuth(name, "cookie", v)` per cookie (validation, append, redirect stripping)
* ✅ `SessionCookies`: first draft took `login func(ctx) (*http.Response, error)`; bodyclose flagged the ownership
  hand-off, so the source now sends the request itself and forces `http.ErrUseLastResponse`
* ✅ tests: expiry rules, name filter, redirect login, 3 calls through `client.Runtime` = 1 login; coverage 98.3%
* ✅ docs: "Session cookies" section + `sessionCookies` snippet
