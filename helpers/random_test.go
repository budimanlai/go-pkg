package helpers

import (
	"strings"
	"sync"
	"testing"
)

// collectConcurrent calls gen from several goroutines at the same time and
// returns every generated value.
func collectConcurrent(gen func() string, goroutines, perGoroutine int) []string {
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = make([]string, 0, goroutines*perGoroutine)
	)
	start := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]string, 0, perGoroutine)
			<-start
			for i := 0; i < perGoroutine; i++ {
				local = append(local, gen())
			}
			mu.Lock()
			out = append(out, local...)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	return out
}

func assertAllUnique(t *testing.T, values []string) {
	t.Helper()
	seen := make(map[string]struct{}, len(values))
	dups := 0
	for _, v := range values {
		if _, ok := seen[v]; ok {
			dups++
			continue
		}
		seen[v] = struct{}{}
	}
	if dups > 0 {
		t.Fatalf("%d of %d generated values were duplicates; output is predictable (time-seeded PRNG?)", dups, len(values))
	}
}

// Regression: GenerateRandomString used math/rand seeded with
// time.Now().UnixNano(), so calls made at the same instant returned the
// same "random" token. With crypto/rand a 24-char alphanumeric collision is
// practically impossible (62^24 values).
func TestGenerateRandomString_UniqueUnderConcurrency(t *testing.T) {
	values := collectConcurrent(func() string { return GenerateRandomString(24) }, 16, 2000)
	assertAllUnique(t, values)
}

// Regression: same issue for GenerateRandomNumberString (10^20 values).
func TestGenerateRandomNumberString_UniqueUnderConcurrency(t *testing.T) {
	values := collectConcurrent(func() string { return GenerateRandomNumberString(20) }, 16, 2000)
	assertAllUnique(t, values)
}

func TestGenerateRandomString_LengthAndCharset(t *testing.T) {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for _, n := range []int{0, 1, 7, 32, 100, 1000} {
		s := GenerateRandomString(n)
		if len(s) != n {
			t.Fatalf("GenerateRandomString(%d) returned length %d", n, len(s))
		}
		for _, c := range s {
			if !strings.ContainsRune(charset, c) {
				t.Fatalf("GenerateRandomString(%d) returned char %q outside charset", n, c)
			}
		}
	}
}

func TestGenerateRandomNumberString_LengthAndCharset(t *testing.T) {
	for _, n := range []int{0, 1, 6, 20, 1000} {
		s := GenerateRandomNumberString(n)
		if len(s) != n {
			t.Fatalf("GenerateRandomNumberString(%d) returned length %d", n, len(s))
		}
		for _, c := range s {
			if c < '0' || c > '9' {
				t.Fatalf("GenerateRandomNumberString(%d) returned non-digit %q", n, c)
			}
		}
	}
}

// Every character of the charset must be reachable and roughly uniform
// (guards against modulo bias or a truncated charset in the implementation).
func TestGenerateRandomString_Distribution(t *testing.T) {
	const charset = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	s := GenerateRandomString(62 * 2000)
	counts := map[rune]int{}
	for _, c := range s {
		counts[c]++
	}
	if len(counts) != len(charset) {
		t.Fatalf("expected all %d charset characters, got %d", len(charset), len(counts))
	}
	for c, n := range counts {
		// expected 2000 per char; allow a wide margin (>10 sigma) to stay non-flaky
		if n < 1500 || n > 2500 {
			t.Fatalf("character %q appeared %d times, expected about 2000", c, n)
		}
	}
}
