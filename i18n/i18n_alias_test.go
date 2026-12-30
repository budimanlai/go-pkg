package i18n

import (
	"fmt"
	"io"
	"net/http/httptest"
	"sync"
	"testing"
	"unsafe"

	"github.com/gofiber/fiber/v2"
	"github.com/nicksnyder/go-i18n/v2/i18n"
	"github.com/valyala/fasthttp"
	"golang.org/x/text/language"
)

func aliasConfig() I18nConfig {
	return I18nConfig{
		DefaultLanguage: language.English,
		SupportedLangs:  []string{"en", "id"},
		LocalesPath:     "../locales",
	}
}

// Regression: kunci map Localizer tidak boleh mengalias buffer pemanggil.
func TestTranslateWithConfig_KeyDoesNotAliasCallerBuffer(t *testing.T) {
	m, err := NewI18nManager(aliasConfig())
	if err != nil {
		t.Fatal(err)
	}
	buf := []byte("id")
	lang := unsafe.String(&buf[0], len(buf))
	m.TranslateWithConfig(lang, &i18n.LocalizeConfig{MessageID: "tidak_ada"})
	copy(buf, "zz") // buffer request dipakai ulang

	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.Localizer["id"]; !ok {
		t.Errorf("kunci 'id' hilang; keys=%v", keysOf(m.Localizer))
	}
	if _, ok := m.Localizer["zz"]; ok {
		t.Error("kunci Localizer ikut berubah mengikuti buffer pemanggil")
	}
}

func keysOf(m map[string]*i18n.Localizer) []string {
	var k []string
	for key := range m {
		k = append(k, key)
	}
	return k
}

// Regression: extractLanguage harus mengembalikan string milik config,
// bukan string yang mengalias buffer request Fiber.
func TestExtractLanguage_DoesNotAliasRequestBuffer(t *testing.T) {
	app := fiber.New()
	fctx := &fasthttp.RequestCtx{}
	fctx.Request.SetRequestURI("/?lang=id")
	c := app.AcquireCtx(fctx)
	defer app.ReleaseCtx(c)

	got := extractLanguage(c, aliasConfig())
	// timpa buffer request seperti pemakaian ulang pool
	fctx.Request.Reset()
	fctx.Request.SetRequestURI("/?lang=zz")
	c.Query("lang")
	if got != "id" {
		t.Fatalf("bahasa berubah mengikuti buffer request: %q", got)
	}

	fctx2 := &fasthttp.RequestCtx{}
	fctx2.Request.Header.Set("Accept-Language", "id-ID,id;q=0.9")
	c2 := app.AcquireCtx(fctx2)
	defer app.ReleaseCtx(c2)
	got = extractLanguage(c2, aliasConfig())
	fctx2.Request.Header.Set("Accept-Language", "zz-ZZ,zz;q=0.9")
	if got != "id" {
		t.Fatalf("Accept-Language: bahasa berubah: %q", got)
	}
}

// Regression: request paralel dengan bahasa berbeda tidak boleh saling tertukar
// dan map Localizer hanya berisi bahasa yang didukung.
func TestMiddleware_ParallelRequests_LanguageNotSwapped(t *testing.T) {
	m, err := NewI18nManager(aliasConfig())
	if err != nil {
		t.Fatal(err)
	}
	app := fiber.New()
	app.Use(I18nMiddleware(aliasConfig()))
	app.Get("/", func(c *fiber.Ctx) error {
		want := c.Query("want")
		got := GetLanguage(c)
		m.TranslateWithConfig(got, &i18n.LocalizeConfig{MessageID: "tidak_ada"})
		if got != want {
			return c.Status(500).SendString(fmt.Sprintf("want %s got %s", want, got))
		}
		return c.SendString(got)
	})
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			lang := []string{"en", "id"}[i%2]
			for j := 0; j < 100; j++ {
				resp, err := app.Test(httptest.NewRequest("GET", "/?lang="+lang+"&want="+lang, nil), -1)
				if err != nil {
					t.Error(err)
					return
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Errorf("%s", b)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	m.mu.RLock()
	defer m.mu.RUnlock()
	for k := range m.Localizer {
		if k != "en" && k != "id" {
			t.Errorf("kunci Localizer korup: %q", k)
		}
	}
}
