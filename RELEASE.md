v1.0.9 (belum dirilis)
- Security fix i18n: map Localizer di TranslateWithConfig dilindungi RWMutex (sebelumnya "concurrent map writes" / data race)
- Security fix helpers: GenerateRandomString dan GenerateRandomNumberString memakai crypto/rand (sebelumnya math/rand yang di-seed waktu, bisa ditebak). Signature, panjang, dan charset tidak berubah
- Security fix base: FindByID, Delete, ForceDelete tidak lagi meneruskan id sebagai potongan SQL mentah (SQL injection lewat :id)
- Security fix i18n: kunci map Localizer dan hasil extractLanguage tidak lagi mengalias buffer request Fiber (bahasa respons bisa tertukar pada request paralel); backport lookupSupported dan strings.Clone dari v3
- Security fix middleware/auth: DbKeyProvider.Remove dan RemoveAll kini menonaktifkan key (status inactive), sebelumnya no-op yang mengembalikan nil
- Security fix middleware/auth: SecretKey kosong/whitespace ditolak saat parse token dan GenerateToken (error ErrJWTEmptySecret); token yang ditandatangani key kosong tidak lagi lolos
- Test: TestNormalizePhoneNumber disesuaikan dengan perilaku kode saat ini (implementasi tidak diubah); TestNewJWTAuth memakai default ContextKey "claims"
- MASALAH DIKETAHUI (tidak diperbaiki di v1): cache Redis (EnableCache) menyimpan entity lewat JSON sehingga field bertag json:"-" (mis. Password) hilang dari cache; Update berbasis entity dari cache dapat menimpa kolom itu di database dengan nilai kosong. TIDAK AMAN dipakai dengan entity yang punya field json:"-"; matikan EnableCache untuk entity tersebut atau pindah ke jalur v3 yang sudah memperbaikinya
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