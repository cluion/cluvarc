// Package password hashes and verifies passwords with Argon2id.
package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"golang.org/x/crypto/argon2"
)

// The parameters follow the OWASP baseline for Argon2id.
const (
	memoryKiB = 19 * 1024
	passes    = 2
	threads   = 1
	saltLen   = 16
	keyLen    = 32
)

// ErrInvalidHash reports a stored hash that is not an Argon2id hash in PHC format.
var ErrInvalidHash = errors.New("password: invalid hash")

// Hash returns pw hashed with a random salt, as a PHC string such as "$argon2id$v=19$m=19456,t=2,p=1$<salt>$<hash>".
// Hashing waits while GOMAXPROCS other hashes run; it returns the context's error if ctx ends first.
func Hash(ctx context.Context, pw string) (string, error) {
	salt := make([]byte, saltLen)
	rand.Read(salt)
	p := params{memory: memoryKiB, passes: passes, threads: threads}
	key, err := p.key(ctx, pw, salt, keyLen)
	if err != nil {
		return "", err
	}
	return format(p, salt, key), nil
}

// Verify reports whether pw matches hash, comparing in constant time.
// It returns ErrInvalidHash when hash cannot be parsed, and waits for a free slot as Hash does.
func Verify(ctx context.Context, hash, pw string) (bool, error) {
	p, salt, key, err := parse(hash)
	if err != nil {
		return false, err
	}
	got, err := p.key(ctx, pw, salt, uint32(len(key)))
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, key) == 1, nil
}

// NeedsRehash reports whether hash was made with other parameters than Hash uses now, or cannot be parsed.
// Rehash the password after a successful login when it returns true.
func NeedsRehash(hash string) bool {
	p, salt, key, err := parse(hash)
	return err != nil || p != (params{memory: memoryKiB, passes: passes, threads: threads}) || len(salt) != saltLen || len(key) != keyLen
}

type params struct {
	memory, passes uint32
	threads        uint8
}

// slots lets at most GOMAXPROCS hashes run at once, so a flood of sign-ins queues instead of exhausting memory.
var slots = make(chan struct{}, runtime.GOMAXPROCS(0))

func (p params) key(ctx context.Context, pw string, salt []byte, n uint32) ([]byte, error) {
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-slots }()
	return argon2.IDKey([]byte(pw), salt, p.passes, p.memory, p.threads, n), nil
}

var b64 = base64.RawStdEncoding

func format(p params, salt, key []byte) string {
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.memory, p.passes, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

// Limits on parsed hashes, a few times the current parameters, so a corrupted or tampered hash cannot make Verify use much more memory or time.
const (
	maxMemoryKiB = 64 * 1024
	maxPasses    = 10
	maxThreads   = 4
)

func parse(hash string) (params, []byte, []byte, error) {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return params{}, nil, nil, ErrInvalidHash
	}
	var p params
	// Formatting the scanned values again rejects anything Sscanf would tolerate, such as trailing text.
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.passes, &p.threads); err != nil ||
		fmt.Sprintf("m=%d,t=%d,p=%d", p.memory, p.passes, p.threads) != parts[3] {
		return params{}, nil, nil, ErrInvalidHash
	}
	salt, err1 := b64.DecodeString(parts[4])
	key, err2 := b64.DecodeString(parts[5])
	switch {
	case err1 != nil || err2 != nil,
		p.memory < 8*uint32(p.threads) || p.memory > maxMemoryKiB,
		p.passes < 1 || p.passes > maxPasses,
		p.threads < 1 || p.threads > maxThreads,
		len(salt) < 8 || len(salt) > 64,
		len(key) < 16 || len(key) > 64:
		return params{}, nil, nil, ErrInvalidHash
	}
	return p, salt, key, nil
}
