package i18n

import (
	"fmt"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gofiber/fiber/v3"
	"golang.org/x/text/language"
)

func newTestManager(t *testing.T) *I18nManager {
	t.Helper()
	m, err := NewI18nManager(I18nConfig{
		DefaultLanguage: language.English,
		SupportedLangs:  []string{"en", "id", "zh"},
		LocalesPath:     "../locales",
	})
	if err != nil {
		t.Fatalf("NewI18nManager: %v", err)
	}
	return m
}

// Regression: TranslateWithConfig wrote m.Localizer without a lock, so the
// first concurrent requests after start-up caused "fatal error: concurrent
// map writes" (unrecoverable) and data races. Run with -race.
func TestTranslate_ConcurrentFirstUse(t *testing.T) {
	for round := 0; round < 20; round++ {
		m := newTestManager(t)
		langs := []string{"en", "id", "zh", "fr", "de", "ja", "ko", "es"}

		var wg sync.WaitGroup
		start := make(chan struct{})
		for g := 0; g < 32; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				<-start
				for i := 0; i < 50; i++ {
					lang := langs[(g+i)%len(langs)]
					// unique unsupported tags force new map entries
					if i%5 == 0 {
						lang = fmt.Sprintf("x%d-%d", g, i)
					}
					if got := m.Translate(lang, "app.success", nil); got == "" {
						t.Errorf("empty translation for %q", lang)
					}
				}
			}(g)
		}
		close(start)
		wg.Wait()
	}
}

// Regression (related): extractLanguage returned a string that aliased the
// request buffer (query/header). Stored values (Locals, localizer map keys)
// could later change to the content of another request. The middleware must
// return an independent copy (an element of SupportedLangs).
func TestI18nMiddleware_LanguageDoesNotAliasRequestBuffer(t *testing.T) {
	config := I18nConfig{
		DefaultLanguage: language.English,
		SupportedLangs:  []string{"en", "id", "zh"},
	}
	app := fiber.New()
	app.Use(I18nMiddleware(config))

	var (
		mu       sync.Mutex
		captured []string
	)
	app.Get("/t", func(c fiber.Ctx) error {
		mu.Lock()
		captured = append(captured, GetLanguage(c))
		mu.Unlock()
		return c.SendStatus(fiber.StatusOK)
	})

	want := []string{}
	for i := 0; i < 200; i++ {
		lang := []string{"id", "zh"}[i%2]
		want = append(want, lang)
		req := httptest.NewRequest("GET", "/t?lang="+lang, nil)
		if i%3 == 0 {
			req = httptest.NewRequest("GET", "/t", nil)
			req.Header.Set("Accept-Language", lang+";q=0.9")
		}
		if _, err := app.Test(req); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		// Overwrite the pooled request buffer with different bytes.
		junk := httptest.NewRequest("GET", "/t?lang=qq&x=zzzzzzzzzzzzzzzz", nil)
		junk.Header.Set("Accept-Language", "qq")
		if _, err := app.Test(junk); err != nil {
			t.Fatalf("junk request %d: %v", i, err)
		}
		want = append(want, "en")
	}

	mu.Lock()
	defer mu.Unlock()
	for i, got := range captured {
		if got != want[i] {
			t.Fatalf("captured[%d] = %q, want %q (language string aliases a reused request buffer)", i, got, want[i])
		}
	}
}
