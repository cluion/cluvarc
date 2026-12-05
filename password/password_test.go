package password

import (
	"errors"
	"strings"
	"testing"
)

func TestHashAndVerify(t *testing.T) {
	h := Hash("correct horse battery staple")
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("hash = %s", h)
	}
	if h == Hash("correct horse battery staple") {
		t.Fatal("two hashes of the same password must differ by salt")
	}
	for pw, want := range map[string]bool{"correct horse battery staple": true, "correct horse battery stapl": false, "": false} {
		if ok, err := Verify(h, pw); err != nil || ok != want {
			t.Errorf("Verify(%q) = %v, %v; want %v", pw, ok, err, want)
		}
	}
	if NeedsRehash(h) {
		t.Fatal("a fresh hash does not need rehashing")
	}
}

func TestVerifyRejectsInvalidHashes(t *testing.T) {
	valid := Hash("pw")
	parts := strings.Split(valid, "$")
	with := func(i int, v string) string {
		p := append([]string(nil), parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	for _, h := range []string{
		"",
		"plain text",
		"$2y$10$abcdefghijklmnopqrstuv",
		strings.TrimPrefix(valid, "$"),
		with(1, "argon2i"),
		with(2, "v=16"),
		with(3, "m=19456,t=2,p=1,x=1"),
		with(3, "m=19456,t=2"),
		with(3, "m=4294967295,t=2,p=1"),
		with(3, "m=65537,t=2,p=1"),
		with(3, "m=19456,t=0,p=1"),
		with(3, "m=19456,t=11,p=1"),
		with(3, "m=19456,t=2,p=0"),
		with(3, "m=19456,t=2,p=5"),
		with(4, "not base64!"),
		with(4, "c2FsdA"),
		with(5, ""),
		valid + "$extra",
	} {
		if ok, err := Verify(h, "pw"); ok || !errors.Is(err, ErrInvalidHash) {
			t.Errorf("Verify(%q) = %v, %v; want ErrInvalidHash", h, ok, err)
		}
		if !NeedsRehash(h) {
			t.Errorf("NeedsRehash(%q) should be true for an invalid hash", h)
		}
	}
}

func TestNeedsRehashWhenParametersChange(t *testing.T) {
	salt := make([]byte, saltLen)
	old := params{memory: 4096, passes: 3, threads: 1}
	h := format(old, salt, old.key("pw", salt, keyLen))
	if ok, err := Verify(h, "pw"); !ok || err != nil {
		t.Fatalf("hashes with older parameters must still verify: %v, %v", ok, err)
	}
	if !NeedsRehash(h) {
		t.Fatal("older parameters need rehashing")
	}
}

func FuzzVerify(f *testing.F) {
	f.Add(Hash("pw"), "pw")
	f.Add("$argon2id$v=19$m=8,t=1,p=1$c2FsdHNhbHQ$aGFzaGhhc2hoYXNoaGFzaA", "x")
	f.Fuzz(func(t *testing.T, hash, pw string) {
		ok, err := Verify(hash, pw)
		if err != nil && ok {
			t.Fatal("Verify reported a match together with an error")
		}
	})
}
