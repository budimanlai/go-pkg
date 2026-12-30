package auth

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
)

// JWTConfig defines the configuration for JWT middleware.
type JWTConfig struct {
	// SecretKey is used to sign and validate JWT tokens.
	// Required: NewJWTAuth panics if it is empty or whitespace only.
	SecretKey string

	// SigningMethod defines the signing method (default: HS256)
	SigningMethod string

	// ExpirationTime defines the token expiration duration
	ExpirationTime time.Duration

	// Issuer is the issuer of the token
	Issuer string

	// TokenLookup defines where to look for the JWT token
	// Format: "<source>:<name>"
	// Possible values:
	// - "header:Authorization"
	// - "query:token"
	// - "cookie:jwt"
	// Default: "header:Authorization"
	TokenLookup string

	// AuthScheme defines the authorization scheme (default: "Bearer")
	AuthScheme string

	// ContextKey is the key used to store user claims in context
	// Default: "user"
	ContextKey string

	// SuccessHandler is called after successful JWT validation
	SuccessHandler func(c fiber.Ctx, claims jwt.MapClaims) error

	// ErrorHandler is called when JWT validation fails
	ErrorHandler fiber.ErrorHandler
}

// JWTAuth provides JWT Authentication middleware for Fiber.
type JWTAuth struct {
	config JWTConfig
	mu     sync.RWMutex
}

var (
	// ErrJWTMissing indicates that JWT token is missing
	ErrJWTMissing = errors.New("missing or malformed JWT")

	// ErrJWTInvalid indicates that JWT token is invalid
	ErrJWTInvalid = errors.New("invalid or expired JWT")

	// ErrJWTEmptySecret indicates that the JWT secret key is empty or whitespace only.
	ErrJWTEmptySecret = errors.New("jwt: secret key must not be empty")
)

// isEmptySecret reports whether a secret key is unusable (empty or whitespace only).
func isEmptySecret(secret string) bool {
	return strings.TrimSpace(secret) == ""
}

// NewJWTAuth creates a new instance of JWTAuth middleware.
//
// It panics with ErrJWTEmptySecret if config.SecretKey is empty or whitespace
// only: an empty HMAC key would let anyone forge valid tokens, so a missing
// secret (e.g. an unset environment variable) must stop start-up.
func NewJWTAuth(config JWTConfig) *JWTAuth {
	if isEmptySecret(config.SecretKey) {
		panic(ErrJWTEmptySecret)
	}

	// Set defaults
	if config.SigningMethod == "" {
		config.SigningMethod = "HS256"
	}
	if config.TokenLookup == "" {
		config.TokenLookup = "header:Authorization"
	}
	if config.AuthScheme == "" {
		config.AuthScheme = "Bearer"
	}
	if config.ContextKey == "" {
		config.ContextKey = "user"
	}

	return &JWTAuth{
		config: config,
	}
}

// Middleware returns the Fiber middleware handler for JWT Authentication.
func (j *JWTAuth) Middleware() fiber.Handler {
	return func(c fiber.Ctx) error {
		// Extract token from request
		tokenString, err := j.extractToken(c)
		if err != nil {
			if j.config.ErrorHandler != nil {
				return j.config.ErrorHandler(c, err)
			}
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error":   "Unauthorized",
				"message": err.Error(),
			})
		}

		// Take one consistent snapshot of the mutable settings, then release
		// the lock before parsing. Holding the read lock while the key
		// func re-acquired it deadlocked against a concurrent SetSecretKey.
		j.mu.RLock()
		secretKey := j.config.SecretKey
		signingMethod := j.config.SigningMethod
		successHandler := j.config.SuccessHandler
		j.mu.RUnlock()

		token, err := parseJWT(tokenString, secretKey, signingMethod)

		if err != nil || token == nil || !token.Valid {
			if j.config.ErrorHandler != nil {
				return j.config.ErrorHandler(c, ErrJWTInvalid)
			}
			return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
				"error":   "Unauthorized",
				"message": "Invalid or expired JWT",
			})
		}

		// Extract claims
		var claims jwt.MapClaims
		if mapClaims, ok := token.Claims.(jwt.MapClaims); ok {
			claims = mapClaims
		} else {
			claims = jwt.MapClaims{}
		}

		// Store claims in context
		c.Locals(j.config.ContextKey, claims)
		c.Locals("user_token", claims["ses"])

		// Call success handler if provided
		if successHandler != nil {
			if err := successHandler(c, claims); err != nil {
				if j.config.ErrorHandler != nil {
					return j.config.ErrorHandler(c, err)
				}
				return c.Status(fiber.StatusUnauthorized).JSON(fiber.Map{
					"error":   "Unauthorized",
					"message": err.Error(),
				})
			}
		}

		return c.Next()
	}
}

// extractToken extracts JWT token from request based on TokenLookup configuration
func (j *JWTAuth) extractToken(c fiber.Ctx) (string, error) {
	parts := strings.Split(j.config.TokenLookup, ":")
	if len(parts) != 2 {
		return "", ErrJWTMissing
	}

	source := parts[0]
	name := parts[1]

	var tokenString string

	switch source {
	case "header":
		authHeader := c.Get(name)
		if authHeader == "" {
			return "", ErrJWTMissing
		}

		// Check for Bearer scheme
		if j.config.AuthScheme != "" {
			prefix := j.config.AuthScheme + " "
			if !strings.HasPrefix(authHeader, prefix) {
				return "", ErrJWTMissing
			}
			tokenString = strings.TrimPrefix(authHeader, prefix)
		} else {
			tokenString = authHeader
		}

	case "query":
		tokenString = c.Query(name)
		if tokenString == "" {
			return "", ErrJWTMissing
		}

	case "cookie":
		tokenString = c.Cookies(name)
		if tokenString == "" {
			return "", ErrJWTMissing
		}

	default:
		return "", ErrJWTMissing
	}

	return tokenString, nil
}

// parseJWT parses and validates tokenString with the given key and algorithm.
// It takes no locks. A token is never accepted when secretKey is empty.
func parseJWT(tokenString, secretKey, signingMethod string) (*jwt.Token, error) {
	if isEmptySecret(secretKey) {
		return nil, ErrJWTEmptySecret
	}

	// Determine claims type
	var claims jwt.Claims = jwt.MapClaims{}

	// Parse token
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
		// Validate signing method
		if token.Method.Alg() != signingMethod {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(secretKey), nil
	})

	return token, err
}

// GetSecretKey returns the secret key used for JWT signing
func (j *JWTAuth) GetSecretKey() string {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.config.SecretKey
}

// SetSecretKey sets a new secret key for JWT signing dynamically.
// An empty or whitespace-only key is rejected with ErrJWTEmptySecret and the
// current key is kept.
func (j *JWTAuth) SetSecretKey(secretKey string) error {
	if isEmptySecret(secretKey) {
		return ErrJWTEmptySecret
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.config.SecretKey = secretKey
	return nil
}

// GetSigningMethod returns the signing method
func (j *JWTAuth) GetSigningMethod() string {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.config.SigningMethod
}

// GetContextKey returns the context key for storing claims
func (j *JWTAuth) GetContextKey() string {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.config.ContextKey
}

// GenerateToken generates a new JWT token for the given user token
func (j *JWTAuth) GenerateToken(userToken string) (string, error) {
	j.mu.RLock()
	secretKey := j.config.SecretKey
	expiration := j.config.ExpirationTime
	issuer := j.config.Issuer
	j.mu.RUnlock()

	if isEmptySecret(secretKey) {
		return "", ErrJWTEmptySecret
	}

	expirationTime := time.Now().Add(expiration)

	claims := jwt.MapClaims{
		"ses": userToken,
		"exp": jwt.NewNumericDate(expirationTime),
		"iat": jwt.NewNumericDate(time.Now()),
		"iss": issuer,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenString, err := token.SignedString([]byte(secretKey))
	if err != nil {
		return "", err
	}

	return tokenString, nil
}

func (j *JWTAuth) SetSuccessHandler(handler func(c fiber.Ctx, claims jwt.MapClaims) error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.config.SuccessHandler = handler
}
