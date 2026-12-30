package auth

import (
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
)

func validClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"ses": "session-1",
		"exp": time.Now().Add(time.Hour).Unix(),
	}
}

// Regression: Middleware took j.mu.RLock and then the parser's key func
// called GetSecretKey, which took RLock again. A SetSecretKey waiting for
// the write lock between the two RLocks deadlocked every JWT request.
// The test runs parallel requests through Middleware while rotating the
// secret and fails if the work does not finish in time.
func TestJWTMiddleware_NoDeadlockOnSecretRotation(t *testing.T) {
	const secret = "rotation-secret"
	jwtAuth := NewJWTAuth(JWTConfig{SecretKey: secret})

	var successCalls atomic.Int64
	app := fiber.New()
	app.Use(jwtAuth.Middleware())
	app.Get("/p", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })
	token := generateTestToken(secret, validClaims(), "HS256")

	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		var wg sync.WaitGroup
		for g := 0; g < 64; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 300; i++ {
					select {
					case <-stop:
						return
					default:
					}
					req := httptest.NewRequest("GET", "/p", nil)
					req.Header.Set("Authorization", "Bearer "+token)
					// Timeout 0: wait for the handler, so a deadlock blocks here.
					resp, err := app.Test(req, fiber.TestConfig{Timeout: 0})
					if err == nil && resp.StatusCode == fiber.StatusOK {
						successCalls.Add(1)
					}
				}
			}()
		}
		readersDone := make(chan struct{})
		var wgWriter sync.WaitGroup
		for w := 0; w < 4; w++ {
			wgWriter.Add(1)
			go func() {
				defer wgWriter.Done()
				for {
					select {
					case <-stop:
						return
					case <-readersDone:
						return
					default:
					}
					// Same value: tokens stay valid, but the write lock is taken.
					jwtAuth.SetSecretKey(secret)
					jwtAuth.SetSuccessHandler(func(c fiber.Ctx, claims jwt.MapClaims) error { return nil })
				}
			}()
		}
		wg.Wait()
		close(readersDone)
		wgWriter.Wait()
	}()

	select {
	case <-finished:
	case <-time.After(20 * time.Second):
		close(stop)
		t.Fatal("JWT middleware deadlocked while the secret was being rotated")
	}
	if successCalls.Load() == 0 {
		t.Fatal("no request succeeded")
	}
}

// Regression: an empty SecretKey (e.g. env var not set) was accepted, so
// anyone could sign tokens with an empty HMAC key. NewJWTAuth must refuse it.
func TestNewJWTAuth_RejectsEmptySecret(t *testing.T) {
	for _, secret := range []string{"", "   ", "\t\n"} {
		func() {
			defer func() {
				if r := recover(); r == nil {
					t.Errorf("NewJWTAuth accepted empty SecretKey %q", secret)
				}
			}()
			NewJWTAuth(JWTConfig{SecretKey: secret})
		}()
	}
}

// Regression: SetSecretKey("") must not replace a valid key with an empty one.
func TestSetSecretKey_RejectsEmptySecret(t *testing.T) {
	jwtAuth := NewJWTAuth(JWTConfig{SecretKey: "valid-secret"})
	jwtAuth.SetSecretKey("")
	jwtAuth.SetSecretKey("  ")
	if got := jwtAuth.GetSecretKey(); got != "valid-secret" {
		t.Fatalf("secret changed to %q after SetSecretKey with an empty value", got)
	}
}

// Regression: a token signed with an empty key must never be accepted, even
// if a JWTAuth somehow ends up without a secret (defence in depth).
func TestJWTMiddleware_RejectsTokenWhenSecretEmpty(t *testing.T) {
	jwtAuth := &JWTAuth{config: JWTConfig{
		SigningMethod: "HS256",
		TokenLookup:   "header:Authorization",
		AuthScheme:    "Bearer",
		ContextKey:    "user",
	}}
	app := fiber.New()
	app.Use(jwtAuth.Middleware())
	app.Get("/p", func(c fiber.Ctx) error { return c.SendStatus(fiber.StatusOK) })

	forged := generateTestToken("", validClaims(), "HS256")
	req := httptest.NewRequest("GET", "/p", nil)
	req.Header.Set("Authorization", "Bearer "+forged)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != fiber.StatusUnauthorized {
		t.Fatalf("token signed with an empty key got status %d, want 401", resp.StatusCode)
	}

	if _, err := jwtAuth.GenerateToken("session"); err == nil {
		t.Fatal("GenerateToken succeeded without a secret key")
	}
}
