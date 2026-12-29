> [!NOTE]
> Last revision: 2026-12-08 — sketch, all questions settled; companion to [client-credentials.md](client-credentials.md).

# Client credentials: API sketch

## 1. Context-aware writer (root package `runtime`)

```go
// ClientAuthInfoWriterContext extends [ClientAuthInfoWriter] with the request context.
//
// The client runtime calls AuthenticateRequestContext when the writer implements it,
// and AuthenticateRequest otherwise. In v2 this method moves into ClientAuthInfoWriter.
type ClientAuthInfoWriterContext interface {
	ClientAuthInfoWriter
	AuthenticateRequestContext(context.Context, ClientRequest, strfmt.Registry) error
}

type ClientAuthInfoWriterContextFunc func(context.Context, ClientRequest, strfmt.Registry) error

func (fn ClientAuthInfoWriterContextFunc) AuthenticateRequestContext(ctx context.Context, r ClientRequest, reg strfmt.Registry) error {
	return fn(ctx, r, reg)
}

// AuthenticateRequest calls fn with context.Background().
func (fn ClientAuthInfoWriterContextFunc) AuthenticateRequest(r ClientRequest, reg strfmt.Registry) error {
	return fn(context.Background(), r, reg)
}
```

Internal helper in `client/internal/request`:

```go
func authenticate(ctx context.Context, auth runtime.ClientAuthInfoWriter, r runtime.ClientRequest, reg strfmt.Registry) error {
	if c, ok := auth.(runtime.ClientAuthInfoWriterContext); ok {
		return c.AuthenticateRequestContext(ctx, r, reg)
	}
	return auth.AuthenticateRequest(r, reg)
}
```

Nothing changes for generated code: `authInfo runtime.ClientAuthInfoWriter` accepts the new type as is.

## 2. Credentials helper (package `client/credentials`)

```go
// Source fetches a credential. A zero expiry means "never expires".
type Source[T any] func(ctx context.Context) (value T, expiry time.Time, err error)

// New returns a cache that calls src at most once per validity period.
// Concurrent callers wait for the same fetch. A failed fetch is returned to its callers
// and the next call tries again.
func New[T any](src Source[T], opts ...Option) *Cache[T]

func (c *Cache[T]) Get(ctx context.Context) (T, error)
func (c *Cache[T]) Invalidate() // for users; the v2 auth middleware will call it on 401

type Option func(*options)
func WithLeeway(d time.Duration) Option // default 10s
func WithClock(now func() time.Time) Option // tests

// Writers.
func Bearer(c *Cache[string]) runtime.ClientAuthInfoWriter
func APIKey(name, in string, c *Cache[string]) runtime.ClientAuthInfoWriter
func Basic(c *Cache[UserPassword]) runtime.ClientAuthInfoWriter
```

The writers return a `runtime.ClientAuthInfoWriterContextFunc`, so they fit `DefaultAuthentication`, per-call
`authInfo` and `client.Compose` unchanged.

## 3. Ready-made sources (package `client/credentials`, stdlib only)

### OAuth2 token type

```go
// Token is an OAuth2 access token (RFC 6749 §5.1).
type Token struct {
	AccessToken  string
	TokenType    string    // "Bearer" when the server omits it
	RefreshToken string    // empty when the server does not rotate it
	Expiry       time.Time // zero when the server sends no expires_in
}

// OAuth2 sets "Authorization: <TokenType> <AccessToken>".
func OAuth2(c *Cache[Token]) runtime.ClientAuthInfoWriter
```

### OAuth2 client credentials (RFC 6749 §4.4) — #2891

```go
type ClientCredentialsConfig struct {
	TokenURL     string
	ClientID     string
	ClientSecret string
	Scopes       []string
	Params       url.Values  // extra form fields, e.g. audience, resource
	AuthStyle    AuthStyle   // AuthInHeader (default, Basic) or AuthInParams
	HTTPClient   *http.Client // default: http.DefaultClient; ctx bounds the call
}

func ClientCredentials(cfg ClientCredentialsConfig) Source[Token]
```

### OAuth2 refresh token (RFC 6749 §6) — #2175

```go
type RefreshTokenConfig struct {
	TokenURL, ClientID, ClientSecret string
	RefreshToken string            // the initial refresh token
	OnRotate     func(Token)       // called when the server returns a new refresh token; persist it
	AuthStyle    AuthStyle
	HTTPClient   *http.Client
}

func RefreshToken(cfg RefreshTokenConfig) Source[Token]
```

The source keeps the current refresh token under a mutex. `OnRotate` covers the `updateToken` callback users wrote
by hand in #2175. An `invalid_grant` error means the refresh token is dead: the source returns it as is, and the user
must re-authenticate.

### Shared token endpoint client (unexported)

* POST `application/x-www-form-urlencoded`, `Accept: application/json` (GitHub answers form-encoded otherwise)
* response read through `io.LimitReader`, cap 1 MiB (security scrub, unbounded reads)
* `expires_in` accepted as a number or a string (some providers send strings; `x/oauth2` does the same)
* non-2xx: parse RFC 6749 §5.2 `{error, error_description, error_uri}` into an exported `*TokenError` with the HTTP
  status, so callers can `errors.As` and test `Code == "invalid_grant"`
* secrets never appear in error messages

### HMAC request signer

```go
type HMACKey struct {
	ID     string
	Secret []byte
}

func HMAC(c *Cache[HMACKey], opts ...HMACOption) runtime.ClientAuthInfoWriter
```

What the writer can see at auth time: method, `GetPath()` (path pattern with path params filled in, no base path,
no escaping), query, headers, body. It cannot see the host or the final URL: the host is set after auth
(`applyHostScheme`). See open question 1.

## Decisions (step 2)

* ✅ HMAC signer deferred to the v2 middleware, which sees the final `*http.Request` (2026-12-08). Now: the
  `HMACSignature` docs example rotates its key through `Cache[hmacKey]`; no `HMAC` writer, no `HMACKey` type.
* ✅ `AuthStyle` auto-detects by default, as `x/oauth2` does (2026-12-08): try Basic in the header, retry with form
  params on a 400 or 401, and remember the style that worked. `AuthInHeader` and `AuthInParams` force one.
* ✅ `HTTPClient` defaults to `http.DefaultClient`; the request ctx bounds the call.
* ✅ `OnRotate` is `func(Token)`, no error: the new refresh token is already live on the server, so a failed save
  must not drop the access token. Users log the failure themselves.
* ✅ The `Bearer`, `APIKey`, `Basic` writers delegate to `client.BearerToken`, `client.APIKeyAuth`, `client.BasicAuth`
  (`credentials` imports `client`; no cycle).

### oauth2 adapter (docs example, not library code)

```go
src := credentials.Source[string](func(_ context.Context) (string, time.Time, error) {
	t, err := ts.Token() // ts: oauth2.TokenSource, e.g. clientcredentials.Config.TokenSource(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	return t.AccessToken, t.Expiry, nil
})
rt.DefaultAuthentication = credentials.Bearer(credentials.New(src))
```

`oauth2.TokenSource.Token()` takes no context, and `ReuseTokenSource` caches already. Users of `x/oauth2` may
prefer `rt.Transport = &oauth2.Transport{Source: ts, Base: ...}`, which works today. The helper is for the
others: home-grown token endpoints, vault lookups, cookie sessions.

## Decisions

* ✅ Package: `client/credentials` (2026-12-08). Section 2 uses the short names this allows.
* ✅ 401 retry waits for the v2 auth middleware (2026-12-08).
* ✅ `client.APIKeyAuth` with an unknown `in` returns a writer that fails at request time (2026-12-08).
* ✅ Generic `Cache[T]`, concrete writers (2026-12-08). The issues only need strings, but `T` covers credentials
  that rotate as a unit: basic auth from a vault lease, signers (key ID + secret, as in our `HMACSignature`
  example). Plan: rewrite that example with a rotating key.
* ✅ Name: `Cache`, not `Helper` (2026-12-08). Docker's helper is an external process; ours is in-process.
