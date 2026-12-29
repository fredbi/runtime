> [!NOTE]
> Last revision: 2026-12-21. Plan approved, tracing fixes committed. All commits stack on one branch and merge with history preserved.
> This revision treats ETag revalidation as an application-level protocol, supported by three helpers and docs.

# ETag revalidation: helpers and docs

## Summary

A Swagger 2.0 spec can declare ETag revalidation in full: `If-None-Match` parameter, `ETag` header, `304` response. Generated
servers and clients already handle it. The developer computes the `ETag` on the server and stores the value on the client.

We document that pattern and add three helpers:

1. a tracing fix, so a `304` no longer marks the client span as failed;
2. an `ETag` matcher for server handlers;
3. a client option, for specs that don't declare the protocol.

A full example then uses them on both sides. The runtime stores no response and computes no `ETag`.

## Context

Origin: [go-swagger#2998](https://github.com/go-swagger/go-swagger/issues/2998), labelled "Candidate v0.39" (January 2027). The
OP's spec declares `ETag` on the `200`, but neither `If-None-Match` nor `304`.

**Why application level.** An auth writer adds a header and leaves the operation's result alone. Revalidation adds an outcome,
"use the value you already have", and only the caller holds that value. Swagger 2.0 also has no equivalent of
`securityDefinitions` for conditional requests.

**Tested on 2026-12-20**, with a server and a client generated from the OP's operation plus `If-None-Match` and `304`:

* the first `GET` returns the payload and `ETag`;
* the second, with `WithIfNoneMatch(&ok.ETag)`, gets a `304` with no body, returned as a `*ListProductsNotModified` error.

**Read in the code:**

* `openTelemetryTransport.SubmitContext` and the opentracing `tracingTransport.Submit` mark the span as failed on any error,
  so also on a `304` that the spec declares.
* Generated responses and `*runtime.APIError` implement `IsCode(int) bool`.
* The generated `ClientOption` is a `func(*runtime.ClientOperation)`, applied before `SubmitContext`. A function returned by
  `client` is assignable to it, and can wrap `op.Params` and `op.Reader`.
* `net/http` has an `If-None-Match` parser in `fs.go` (`checkIfNoneMatch`, `scanETag`, `etagWeakMatch`), all unexported.
* The root module already imports `server-middleware`, so `client` can use the matcher too.

## Trajectory

1. ✅ Tracing fix: `304` is not a failed span. Independent of the rest, can ship alone.
2. ✅ `ETag` matcher in `server-middleware`
3. ✅ Client option in `client`
4. ✅ Full example, server and client, using the helpers [🏁] [📚]
5. ✅ Docs [📚]
   * 📝 Main path: declare the protocol in the spec
   * 📝 Fallback: client option for a spec you don't own
   * 📝 Pointers to third-party caches
6. 🔍 Later, on demand: `If-Match` on writes
7. ⛔ Out of scope
   * ⛔ Storing responses: the caller does it, or a caching `http.RoundTripper`
   * ⛔ Computing the `ETag`: the handler does it, from a row version or a hash
   * ⛔ Middleware that buffers and hashes responses: plain `net/http`, saves bandwidth but still runs the handler
   * ⛔ `Cache-Control`, `Expires`, `Vary`, `stale-*`: they need a cache that applies RFC 9111

## Helper 1: tracing fix

Skip `RecordError` and the error status when the error satisfies `errors.As` with `interface{ IsCode(int) bool }` and
`IsCode(http.StatusNotModified)` returns true. Keep the status code attribute.

* This covers the declared `304`, the `304` read as a default response, and `*runtime.APIError`.
* `ErrNotModified` (helper 3) implements `IsCode` too, so the tracing code needs no special case for it.
* A `304` whose headers fail to parse returns another error, and still marks the span as failed.
* Same condition in `client-middleware/opentracing`. It needs no new symbol from the root module.
* Other `3xx` keep their current behaviour.

## Helper 2: ETag matcher

```go
// Package etag, in server-middleware/etag. Stdlib only.

// Match reports whether the value of an If-None-Match header matches the current entity tag.
func Match(ifNoneMatch, current string) bool
```

Usage in a generated handler:

```go
if params.IfNoneMatch != nil && etag.Match(*params.IfNoneMatch, current) {
	return operations.NewListProductsNotModified().WithETag(current)
}
```

* Weak comparison (RFC 9110 §8.8.3.2): `W/"a"` matches `"a"`.
* Accepts a list. A comma inside a quoted tag does not split it.
* `*` matches any valid `current`, and only when it is alone in the header. An empty or malformed `current` never matches.
* Malformed input: stop at the first bad tag. Stricter than `net/http`: a missing comma between two tags is an error. No error: the handler then sends a normal `200`.
* `current` includes its quotes. An unquoted `current` never matches, so the docs must show the quotes.
* Declare `If-None-Match` as a `string` in the spec, not as a `csv` array: a `csv` array splits on commas inside tags.

## Helper 3: client option

```go
// Revalidators identify the version of a resource that the caller holds.
type Revalidators struct {
	ETag         string // verbatim, quotes and W/ prefix included
	LastModified string // verbatim
}

// ErrNotModified implements IsCode(304).
var ErrNotModified error

func WithRevalidation(v *Revalidators) func(*runtime.ClientOperation)
```

Usage with a generated client:

```go
v := entry.Revalidators // empty on the first call
res, err := api.Operations.ListProducts(params, client.WithRevalidation(&v))
switch {
case errors.Is(err, client.ErrNotModified):
	return entry.Value, nil
case err != nil:
	return nil, err
}
entry = Entry{Value: res.Payload, Revalidators: v}
```

### Request

1. The wrapper calls the original `Params` first, then sets the headers. Revalidators in `v` override a header set by `Params`.
2. `ETag` goes to `If-None-Match`, `LastModified` to `If-Modified-Since`, each when not empty. RFC 9110 gives precedence to
   `If-None-Match`.
3. Strings are sent verbatim: reformatting a date could break a server that compares it as text.
4. With empty validators the request is unchanged, and the response still fills `v`.
5. `GET` only. Any other method fails before the request is sent. On a `PUT`, `If-None-Match` means "fail if it exists", and a
   `HEAD` would fill `v` while the caller holds no value.

### Response

| Response | Result | `v` |
|---|---|---|
| `304`, validators were sent | `ErrNotModified` | Non-empty headers of the `304` replace the fields |
| `304`, no validators sent by the option | Passed to the original reader | Unchanged |
| `200`, same `ETag` as sent | `ErrNotModified`, body not decoded | Same rule as `304` |
| `200`, otherwise | Passed to the original reader | Replaced after a successful decode, emptied if the headers are absent |
| Any other status | Passed to the original reader | Unchanged |

* The `200` comparison uses `etag.Match`, or exact equality for servers that send unquoted ETags. Dates are never compared
  on a `200`.
* If decoding fails, `v` does not change. Otherwise the caller would keep the old value with the new `ETag`, and get `304` for
  data they never received.
* If the spec declares the `304`, the option still returns `ErrNotModified`. Callers who want the typed response use the
  generated parameter without the option.

### Caller's duties, to document

* Store the value and its validators together, under a key that covers everything that changes the response: URL, parameters,
  `Accept`, user identity.
* Do not share one `Revalidators` between concurrent calls: the option writes to it.
* Drop the validators when the value is lost. Otherwise a `304` leaves nothing to return.

## Full example

One small product API, run in-process with `httptest`, in `docs/examples/revalidation/` (module `docs/examples`).

* **Spec** declares `If-None-Match`, `ETag` and `304`.
* **Server** keeps a version number per resource, builds the `ETag` from it, and calls `etag.Match`. No hash of the body.
* **Client A**, spec-declared path: sends the parameter, detects the declared `304`.
* **Client B**, spec without the declarations: same calls with `WithRevalidation`.
* **Client store:** a map guarded by a mutex, value and validators in one entry. It is example code, not an API.
* **Scenario, also run as a test:** first call `200`, second `304`, change the product, third call `200` with a new `ETag`.

`docs/examples` contains no generated code, so this version uses an untyped server and hand-written `ClientOperation`s. A second
version with generated code goes to the go-swagger `examples/` tree once the runtime is released.

## Decisions

Settled by Fred on 2026-12-20:

1. ✅ **One in/out `*Revalidators` for the option.** One argument, and nobody forgets the capture. We dropped
   `WithIfNoneMatch(etag)` plus a capture option, because callers would have to combine the two.
2. ✅ **Example in both repos.** Untyped server and hand-written operations in `docs/examples` here. Generated version in the
   go-swagger `examples/` tree after the runtime release.
3. ✅ **Compare the `ETag` on a `200`.** It answers the OP's literal request, for servers that ignore `If-None-Match`. It
   always saves decoding, but not always the download (see Concerns).
4. ✅ **Names.** `WithRevalidation`, `Revalidators`, `ErrNotModified`. `Validators` would suggest spec validation.
5. ✅ **Package for the matcher.** New package `server-middleware/etag`.

## Concerns

* ❌ **Skipping the body of a `200` does not always skip the download.**
  * Go 1.27 drains an unread HTTP/1.1 body after `Close`, up to 256 KiB and 50 ms, to reuse the connection
    (`maybeDrainBody` in `transport.go`). Go 1.26, which we still support, closes the connection.
  * `KeepAliveTransport` drains the whole body, whatever its size.
  * `Runtime.Debug` reads the whole body to dump it (except `application/octet-stream`).
* ❌ **Content type of a `304`.** `SubmitContext` picks the consumer before it calls `op.Reader`. A `304` with an unregistered
  `Content-Type` fails with `no consumer`, declared or not. A Go server never sends it: `net/http` removes `Content-Type` from a
  `304`. Tested with a raw response. Without `Content-Type`, the runtime uses `DefaultMediaType` and it
  works. Lean: test it, document it, leave `SubmitContext` alone.
* **Repo cooldown**, since May 2026. The tracing fix is a bug fix and fits. Helpers 2 and 3 are features: your call.

## Actions

1. ✅ **Review this plan**
2. ✅ **Tracing fix**, first commit of the stack on branch `feat/etag-revalidation` (renamed from `fix/tracing-not-modified`, pushed to origin 2026-12-21)
   - `client/opentelemetry.go` and `client-middleware/opentracing/opentracing.go`
   - Tests: declared `304`, `*runtime.APIError` with `304`, a `404` still marked as failed
3. ✅ **Matcher**, `server-middleware/etag`
   - Table tests: weak, strong, list, comma inside a tag, `*`, empty, malformed. Fuzz test on the parser.
   - Write our own parser from the RFC grammar. If we copy from `net/http`, keep its BSD notice [😇]
4. ✅ **Client option**, `client/revalidation.go`
   - Tests: one per request rule and per row of the response table, failed decode, consumer never called on a matching
     `200`, `304` with an unregistered `Content-Type`, span status. No change to `Runtime` or `ClientOperation`.
5. ✅ **Full example** and its test, in `docs/examples/revalidation/`
6. ✅ **Docs** [📚]
   - New page: the declared pattern first, then the option, then the caller's duties. Code comes from the example.
   - Recipe for a custom option, for servers that always send a body: wrap `op.Reader`, skip the reader on a `200` whose
     ETag the caller already knows, return `client.ErrNotModified` so the span is not failed. State when the body is still
     downloaded: Go 1.26, `KeepAliveTransport`, `Runtime.Debug`, bodies over 256 KiB on Go 1.27.
   - Link it from `usage/client/requests.md` and `usage/server/`
   - `docs/doc-site/usage/features/_index.md`, the page that lists the standards we follow:
     - add conditional requests to "Client & Server", citing RFC 9110 §13 (conditional requests), §8.8 (`ETag`,
       `Last-Modified`), §13.1.2 (`If-None-Match`), §13.1.3 (`If-Modified-Since`) and §15.4.5 (`304`), with their link targets
     - state the limits: the application stores values and computes the `ETag`, no `If-Match` / `412` helper
     - reword the "HTTP caching" entry under "Not supported (yet)": `Cache-Control` and RFC 9111 only, no longer `ETag`
     - RFC 9111 is listed under "HTTP core" as if we followed it, and again in the hidden "not yet implemented" list:
       remove it from "HTTP core"
   - Third-party caches: check which are maintained before naming one. `Runtime.Transport` accepts a caching
     `RoundTripper`. `NewWithClient` ignores that field: set it on the `http.Client`.
7. ✅ **Quality pass**: `golangci-lint run`, `go test work -race ./...`, patch coverage at least 80%
8. ⏳ **After the release** (PR #589 merged, released as v0.35.0): go-swagger/examples PR #175 opened,
  : generated example in go-swagger, answer on go-swagger#2998
9. 🔍 **`If-Match`** (♥️, separate plan): optimistic locking on writes, strong comparison, `412` on conflict
10. 🔍 **Span status for all 3xx** (to reconsider, no change for now)
    - The OpenTelemetry HTTP semantic conventions leave a client span unset for 1xx to 3xx, and set Error for 4xx, 5xx,
      or another failure: network error, unreadable body, too many redirects.
    - The tracing fix exempts only `304`. A 300, a redirect without `Location`, or a 3xx kept by a `CheckRedirect` that
      returns `http.ErrUseLastResponse` comes back as an error, typed or `*runtime.APIError`, and still marks the span as failed.
    - Possible change: test `IsRedirect()` instead of `IsCode(304)` in both transports. Generated responses,
      `*runtime.APIError` and `ErrNotModified` implement it. Too many redirects stays an error: `Do` returns it without a code.
    - Leave as failed: an undeclared 2xx returned as "unexpected success response". The conventions would leave it unset,
      but the server broke the API contract.

## Achievements

1. Tracing (2026-12-20)
   * ✅ A `304` no longer marks the span as failed, in `client` and `client-middleware/opentracing` ⭐⭐
   * ✅ `WithTracerProvider` takes effect: existing bug, found while testing the first fix ⭐⭐
   * ✅ `tracing.md` corrected: `WithOpenTelemetry` does start a root span ⭐
2. Matcher (2026-12-20)
   * ✅ `server-middleware/etag`, 100% coverage, fuzz test ⭐⭐
3. Client option (2026-12-21)
   * ✅ `client/revalidation.go`: `WithRevalidation`, `Revalidators`, `ErrNotModified`, every rule of the contract tested ⭐⭐
   * `ErrNotModified` implements the full `runtime.ClientResponseStatus`, not only `IsCode`
   * ✅ Exact-equality fallback for unquoted ETags, from the OP's case of a server that ignores `If-None-Match` ⭐
4. Full example (2026-12-21)
   * ✅ `docs/examples/revalidation`: untyped server, three clients (declared parameter, `WithRevalidation`, custom option for
     a server that ignores `If-None-Match`), scenario run as a test ⭐⭐
   * Snippet regions ready for the docs page: `spec`, `serverHandler`, `clientStore`, `declaredClient`, `optionClient`,
     `customOption`
   * The test checks statuses and values, not that the custom option skips decoding: `client` tests cover that
5. Docs (2026-12-21)
   * ✅ `usage/client/revalidation.md`: declared pattern, `WithRevalidation`, custom option, caller's duties, tracing, full
     caching. Built with Hugo 0.172.3 and Relearn 9.6.0: no warning, 6 snippets rendered, links resolve ⭐⭐
   * ✅ Features page: conditional requests with RFC 9110 §8.8.3, §13, §13.1.2, §13.1.3; RFC 9111 out of "HTTP core";
     "Not supported (yet)" lists HTTP caching and `If-Match` ⭐
   * No third-party caching transport named: the page describes the `RoundTripper` slot without recommending a package
6. Quality pass (2026-12-21)
   * ✅ `-race` tests in all four modules, `go vet work`, `golangci-lint --new-from-rev origin/master` in all four: clean
   * ✅ Patch coverage 98.1% (101/103 statement lines). The 2 missed lines return an error from `SetHeaderParam`, which
     the runtime never returns
   * ✅ Comment voice checker and commit-message checker: clean on all 8 commits
7. Generated example (2026-12-21)
   * ✅ go-swagger/examples `etag-revalidation/`: generated server and client, `etag.Match` in the handler, three client
     strategies, end-to-end test, demo, README, doc-site guide, regen step (replay identical) ⭐⭐

## Appendix: answer to go-swagger#2998 (draft, not posted)

Post once go-swagger/examples#175 is merged, then decide whether to close the issue. Points to cover:

1. If you control the spec: declare `If-None-Match` (as a `string`) and a `304` next to the `200`. The generated client
   sends `WithIfNoneMatch(&etag)` and returns `*ListProductsNotModified` on a `304`. Server side: `etag.Match` from
   `server-middleware/etag`.
2. If you don't: pass `client.WithRevalidation(&rv)` to `ListProducts`, check `errors.Is(err, client.ErrNotModified)`.
   It also covers the OP's case: a `200` with the ETag already sent is not decoded, even unquoted.
3. Limit: decoding is skipped, not always the download (Go 1.27 drains up to 256 KiB, `EnableConnectionReuse` reads all).
4. Links: https://go-openapi.github.io/runtime/usage/client/revalidation/ and
   https://github.com/go-swagger/examples/tree/master/etag-revalidation
5. No HTTP cache in the runtime: use a caching `http.RoundTripper` as transport for RFC 9111.
