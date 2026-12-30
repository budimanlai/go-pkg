v3.0.4 (unreleased)
Security fixes from audit review-2612300829 (Critical + High findings).
- base: SQL injection via the :id route parameter fixed. FindByID, Delete and
  ForceDelete bind the id as a parameter on the primary key instead of passing it
  to GORM as an inline condition (a non-numeric string was executed as raw SQL,
  e.g. DELETE /u/1=1 emptied the table). New ErrInvalidID: returned for nil, empty
  or non-numeric ids when the primary key is an integer; BaseHandler answers 404.
  String primary keys (UUID) now work with FindByID/Delete/ForceDelete.
- base (Redis cache): Update after a cache hit no longer blanks fields tagged
  json:"-" (e.g. Password) nor turns *int(0) / *string("") / *bool(false) or
  empty slices into NULL. Entries are MessagePack-encoded
  (github.com/vmihailenco/msgpack/v5, which ignores json tags and keeps nil and
  zero values distinct); the cache key prefix changed to cache:entity:v3:{Type:id}.
  Encode/store failures are logged.
- base (Redis cache), rolling deploy: old and new instances use different keys.
  Old instances keep reading and writing the old keys (cache:entity:<Type>:<id>)
  until they are replaced, and do not see invalidations made by new instances,
  so they may serve stale data for up to the TTL (10 min). Old entries expire by
  TTL; no manual cleanup is needed.
- base (Redis cache): no caching inside transactions (no rolled-back data), cache
  is written synchronously (no data race) and only when no concurrent write has
  invalidated the key; writes inside WithTransaction invalidate again after commit;
  DeleteBatch invalidates synchronously.
- base: new WithoutCache(ctx); BaseHandler.Update uses it for its read-modify-write.
- base: new ErrCacheInvalidation. Behaviour change: cached-repository writes
  (Update, UpdateFields, Delete, Restore, ForceDelete, DeleteBatch) and
  WithTransaction now return an error wrapping ErrCacheInvalidation when the
  database write succeeded but Redis could not be invalidated (previously ignored).
  BaseHandler Update/Delete log this error and still answer success.
  Inside WithTransaction a failed immediate invalidation (Redis down) is only
  logged and retried after commit, so Redis outages no longer roll back
  transactions; only the after-commit failure is returned (data committed).
  With a manual InjectTx transaction the failure is returned as a plain error
  (not ErrCacheInvalidation), since nothing is committed yet.
- types: UTCTime implements encoding.BinaryMarshaler/BinaryUnmarshaler, so it
  survives binary codecs (gob, the MessagePack Redis cache). Before, a cache hit
  returned 0001-01-01 and a following Update wrote it to the database.
- base: string primary keys are matched exactly (no trimming); only an empty id
  is rejected. Integer keys with surrounding spaces return ErrInvalidID.
- i18n: I18nManager is safe for concurrent use (Localizer map guarded by a lock;
  concurrent first use used to crash with "concurrent map writes"). The language
  chosen by I18nMiddleware no longer aliases Fiber's reused request buffer.
- helpers: GenerateRandomString and GenerateRandomNumberString use crypto/rand
  (were math/rand seeded with the current time). Signature, length and charset
  unchanged.
- auth: JWT middleware no longer deadlocks while SetSecretKey rotates the secret;
  SuccessHandler is read under the lock.
- auth: empty JWT secret rejected. Behaviour change: NewJWTAuth panics with
  ErrJWTEmptySecret when SecretKey is empty/whitespace; SetSecretKey now returns
  error (ErrJWTEmptySecret, current key kept) - source compatible for plain calls,
  breaks code that stores the method as func(string); tokens are never accepted
  and GenerateToken fails when the secret is empty.
- auth: DbKeyProvider.Remove deactivates the key (status = 'inactive') and
  RemoveAll deactivates all keys; both previously did nothing and returned nil.
- tests: NormalizePhoneNumber tests and docs aligned with the current behaviour
  (only a leading 08 becomes 628); GenerateTrxID uniqueness test no longer flaky.
- deps: github.com/vmihailenco/msgpack/v5 added (cache serialisation);
  github.com/alicebob/miniredis/v2 added (used by tests only).

v3.0.2
- storage: auto-detect MIME type on S3 uploads instead of hardcoding "image/png"
- storage: S3Config.PublicURL and PrivateURL removed; GetURL and GetSignedURL now build URLs from EndpointURL (breaking change)
- docs: update README.md and docs/storage.md for the storage package changes

v3.0.1
- add function helpers/date.go: FormatDatetime, FormatDatetimePtr
- add migration helpers: databases/migration.go

v3.0.0
- Migrate to Fiber v3
- Module path changed to github.com/Volta-Global/go-pkg/v3
- v1.x.x branch preserved for legacy Fiber v2 support
- Breaking changes from Fiber v3:
  * Handler signature: func(c fiber.Ctx) error (Ctx is now interface)
  * c.BodyParser() → c.Bind().Body()
  * keyauth: KeyLookup field replaced by Extractor (extractors.FromHeader / extractors.FromQuery)
  * basicauth: ContextUsername and ContextPassword fields removed
  * basicauth: Authorizer now receives (user, pass string, c fiber.Ctx) bool
- Fix: JWTAuth default ContextKey corrected to "user"

v1.0.7
- tambah package base. Pindahan dari go-core/base

v1.0.6
- Add package Storage
- Add Auth Middleware:
  * Key Provider: Base Key Provider, DB Api Key Provider
  * Basic HTTP Auth (Authorization: Basic username:password)
  * JWT Auth (Authorization: Bearer xxxxxxx)
  * Header Auth (x-api-key)
  * Query String Auth (?access-token=xxxx)