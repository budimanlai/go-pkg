v1.0.9 (belum dirilis)
- Security fix i18n: map Localizer di TranslateWithConfig dilindungi RWMutex (sebelumnya "concurrent map writes" / data race)
- Security fix helpers: GenerateRandomString dan GenerateRandomNumberString memakai crypto/rand (sebelumnya math/rand yang di-seed waktu, bisa ditebak). Signature, panjang, dan charset tidak berubah
- Security fix base: FindByID, Delete, ForceDelete tidak lagi meneruskan id sebagai potongan SQL mentah (SQL injection lewat :id)
- Fix middleware/auth: deadlock JWT saat SetSecretKey dipanggil bersamaan dengan request (RLock bersarang)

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