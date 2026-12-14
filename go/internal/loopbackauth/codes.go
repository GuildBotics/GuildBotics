package loopbackauth

import (
	"sync"
	"time"
)

// CodeLifetime is how long a single-use code stays usable.
const CodeLifetime = 60 * time.Second

// Codes are the unused single-use codes of entry links or enrollment grants, in
// memory only, so a restart invalidates them. The zero value is ready; it is
// safe for concurrent use.
type Codes[T any] struct {
	mu sync.Mutex
	// byDigest maps the SHA-256 hex of a code to what it stands for.
	byDigest map[string]code[T]
}

type code[T any] struct {
	value   T
	expires time.Time
}

// Issue makes a code of 32 random bytes for value, usable once until
// CodeLifetime after now, and forgets the expired ones.
func (c *Codes[T]) Issue(value T, now time.Time) string {
	secret := RandomSecret(32)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.byDigest == nil {
		c.byDigest = map[string]code[T]{}
	}
	for digest, kept := range c.byDigest {
		if !kept.expires.After(now) {
			delete(c.byDigest, digest)
		}
	}
	c.byDigest[Digest(secret)] = code[T]{value, now.Add(CodeLifetime)}
	return secret
}

// Take removes a code, since each works once, and returns its value if it
// has not expired.
func (c *Codes[T]) Take(secret string, now time.Time) (T, bool) {
	return c.lookup(secret, now, true)
}

// Peek validates a download credential without consuming the token exchange.
func (c *Codes[T]) Peek(secret string, now time.Time) (T, bool) { return c.lookup(secret, now, false) }
func (c *Codes[T]) lookup(secret string, now time.Time, consume bool) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	digest := Digest(secret)
	kept, ok := c.byDigest[digest]
	if consume {
		delete(c.byDigest, digest)
	}
	if !ok || !kept.expires.After(now) {
		var zero T
		return zero, false
	}
	return kept.value, true
}
