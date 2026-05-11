package crypto

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"
)

func newSealer(t *testing.T) *Sealer {
	t.Helper()
	kek := make([]byte, 32)
	if _, err := rand.Read(kek); err != nil {
		t.Fatalf("rand: %v", err)
	}
	s, err := NewSealer(kek)
	if err != nil {
		t.Fatalf("NewSealer: %v", err)
	}
	return s
}

func TestNewSealer_BadKeyLength(t *testing.T) {
	if _, err := NewSealer(make([]byte, 16)); err == nil {
		t.Error("16-byte key should fail")
	}
}

func TestSealOpen_RoundTrip(t *testing.T) {
	s := newSealer(t)
	cases := [][]byte{
		[]byte("k"),
		[]byte("a 32-byte ethereum private key!!"), // 32 bytes
		bytes.Repeat([]byte{0xAB}, 1024),
	}
	for _, want := range cases {
		env, err := s.Seal(want)
		if err != nil {
			t.Fatalf("Seal: %v", err)
		}
		got, err := s.Open(env)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("round trip: got %x, want %x", got, want)
		}
	}
}

func TestSeal_NoncesUnique(t *testing.T) {
	s := newSealer(t)
	pt := []byte("hello")
	a, _ := s.Seal(pt)
	b, _ := s.Seal(pt)
	if bytes.Equal(a.KeyNonce, b.KeyNonce) {
		t.Error("key nonces collided")
	}
	if bytes.Equal(a.DEKNonce, b.DEKNonce) {
		t.Error("dek nonces collided")
	}
	if bytes.Equal(a.Ciphertext, b.Ciphertext) {
		t.Error("ciphertexts collided (non-deterministic encryption broken)")
	}
}

func TestOpen_TamperingDetected(t *testing.T) {
	s := newSealer(t)
	env, err := s.Seal([]byte("secret"))
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		bad  func() Envelope
	}{
		{"flip ciphertext", func() Envelope {
			e := env
			e.Ciphertext = append([]byte(nil), env.Ciphertext...)
			e.Ciphertext[0] ^= 0xFF
			return e
		}},
		{"flip key nonce", func() Envelope {
			e := env
			e.KeyNonce = append([]byte(nil), env.KeyNonce...)
			e.KeyNonce[0] ^= 0xFF
			return e
		}},
		{"flip wrapped dek", func() Envelope {
			e := env
			e.WrappedDEK = append([]byte(nil), env.WrappedDEK...)
			e.WrappedDEK[0] ^= 0xFF
			return e
		}},
		{"flip dek nonce", func() Envelope {
			e := env
			e.DEKNonce = append([]byte(nil), env.DEKNonce...)
			e.DEKNonce[0] ^= 0xFF
			return e
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.Open(tc.bad()); err == nil {
				t.Error("tampered envelope should fail to open")
			}
		})
	}
}

func TestOpen_WrongKEK_Fails(t *testing.T) {
	a := newSealer(t)
	b := newSealer(t)
	env, err := a.Seal([]byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open(env); err == nil {
		t.Error("decrypt with wrong KEK should fail")
	}
}

func TestOpen_EmptyEnvelope(t *testing.T) {
	s := newSealer(t)
	_, err := s.Open(Envelope{})
	if err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty envelope: err = %v", err)
	}
}

func TestWipe(t *testing.T) {
	b := []byte{1, 2, 3, 4}
	Wipe(b)
	for i, v := range b {
		if v != 0 {
			t.Errorf("byte %d = %d, want 0", i, v)
		}
	}
}
