package secretbox_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"sre-platform/backend/internal/secretbox"
)

func newKeyB64(t *testing.T) string {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(key)
}

func newBox(t *testing.T) *secretbox.Box {
	t.Helper()
	b, err := secretbox.New(newKeyB64(t))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b
}

func TestSealOpen_RoundTrip(t *testing.T) {
	b := newBox(t)
	plain := []byte("sk-test-0123456789abcdef")

	ct, nonce, ver, err := b.Seal("llm_api_key", plain)
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if ver != 1 {
		t.Errorf("keyVersion = %d, want 1", ver)
	}
	if len(nonce) != 12 {
		t.Errorf("nonce length = %d, want 12", len(nonce))
	}
	if bytes.Contains(ct, plain) {
		t.Error("ciphertext contains the plaintext")
	}

	got, err := b.Open("llm_api_key", ct, nonce, ver)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Errorf("round trip = %q, want %q", got, plain)
	}
}

func TestSealOpen_EmptyPlaintextRoundTrips(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, err := b.Seal("x", nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := b.Open("x", ct, nonce, ver)
	if err != nil || len(got) != 0 {
		t.Fatalf("Open = %q, %v", got, err)
	}
}

func TestOpen_TamperedCiphertextFails(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, _ := b.Seal("llm_api_key", []byte("sk-test-0123456789abcdef"))
	for i := range ct {
		bad := bytes.Clone(ct)
		bad[i] ^= 0x01
		if _, err := b.Open("llm_api_key", bad, nonce, ver); err != secretbox.ErrDecrypt {
			t.Fatalf("flipping byte %d: err = %v, want ErrDecrypt", i, err)
		}
	}
	if _, err := b.Open("llm_api_key", ct[:len(ct)-1], nonce, ver); err != secretbox.ErrDecrypt {
		t.Errorf("truncated ciphertext: err = %v, want ErrDecrypt", err)
	}
}

func TestOpen_TamperedNonceFails(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, _ := b.Seal("llm_api_key", []byte("sk-test-0123456789abcdef"))
	bad := bytes.Clone(nonce)
	bad[0] ^= 0x01
	if _, err := b.Open("llm_api_key", ct, bad, ver); err != secretbox.ErrDecrypt {
		t.Errorf("err = %v, want ErrDecrypt", err)
	}
}

// A wrong-length nonce makes crypto/cipher's GCM panic; Open must turn that
// into the generic error because the nonce comes from the database.
func TestOpen_WrongNonceLengthIsAnErrorNotAPanic(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, _ := b.Seal("n", []byte("0123456789"))
	for _, bad := range [][]byte{nil, {}, nonce[:11], append(bytes.Clone(nonce), 0)} {
		if _, err := b.Open("n", ct, bad, ver); err != secretbox.ErrDecrypt {
			t.Errorf("nonce len %d: err = %v, want ErrDecrypt", len(bad), err)
		}
	}
}

func TestOpen_WrongKeyFails(t *testing.T) {
	a, b := newBox(t), newBox(t)
	ct, nonce, ver, _ := a.Seal("llm_api_key", []byte("sk-test-0123456789abcdef"))
	if _, err := b.Open("llm_api_key", ct, nonce, ver); err != secretbox.ErrDecrypt {
		t.Fatalf("err = %v, want ErrDecrypt", err)
	}
}

// The credential name is the AAD, so a row copied onto another credential
// (the LLM key into the Slack token slot, say) must not open.
func TestOpen_AADSwapFails(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, err := b.Seal("a", []byte("sk-test-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Open("b", ct, nonce, ver); err != secretbox.ErrDecrypt {
		t.Fatalf("opening as another name: err = %v, want ErrDecrypt", err)
	}
	if _, err := b.Open("", ct, nonce, ver); err != secretbox.ErrDecrypt {
		t.Fatalf("opening with empty name: err = %v, want ErrDecrypt", err)
	}
	if _, err := b.Open("a", ct, nonce, ver); err != nil {
		t.Fatalf("opening as the sealed name should still work: %v", err)
	}
}

func TestOpen_WrongKeyVersionFails(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, _ := b.Seal("a", []byte("sk-test-0123456789abcdef"))
	for _, v := range []int{0, ver + 1, -1} {
		if _, err := b.Open("a", ct, nonce, v); err != secretbox.ErrDecrypt {
			t.Errorf("version %d: err = %v, want ErrDecrypt", v, err)
		}
	}
}

func TestOpen_GenericErrorText(t *testing.T) {
	b := newBox(t)
	ct, nonce, ver, _ := b.Seal("a", []byte("sk-test-0123456789abcdef"))
	_, err := b.Open("b", ct, nonce, ver)
	if err == nil || err.Error() != "secretbox: cannot decrypt" {
		t.Fatalf("err = %v, want exactly %q", err, "secretbox: cannot decrypt")
	}
}

func TestSeal_NoncesDiffer(t *testing.T) {
	b := newBox(t)
	seen := map[string]bool{}
	var firstCT []byte
	for i := 0; i < 200; i++ {
		ct, nonce, _, err := b.Seal("a", []byte("same plaintext, same name"))
		if err != nil {
			t.Fatal(err)
		}
		if seen[string(nonce)] {
			t.Fatalf("nonce repeated after %d seals", i)
		}
		seen[string(nonce)] = true
		if i == 0 {
			firstCT = ct
		} else if bytes.Equal(ct, firstCT) {
			t.Fatal("identical ciphertext for identical plaintext")
		}
	}
}

func TestSeal_RejectsEmptyName(t *testing.T) {
	if _, _, _, err := newBox(t).Seal("", []byte("x")); err == nil {
		t.Error("Seal with an empty name should fail: the name is the AAD")
	}
}

func TestSeal_DoesNotAliasThePlaintext(t *testing.T) {
	b := newBox(t)
	plain := []byte("sk-test-0123456789abcdef")
	ct, nonce, ver, _ := b.Seal("a", plain)
	for i := range plain {
		plain[i] = 0
	}
	got, err := b.Open("a", ct, nonce, ver)
	if err != nil || string(got) != "sk-test-0123456789abcdef" {
		t.Fatalf("Open after zeroing the input = %q, %v", got, err)
	}
}

func TestNew_RejectsBadKeysWithoutEchoingThem(t *testing.T) {
	short := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 16))
	long := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 33))
	url := base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{0xfb}, 32)) // has '-' or '_' in it
	cases := map[string]string{
		"empty":         "",
		"not base64":    "this-is-not-base64!!-SECRETMARKER",
		"16 bytes":      short,
		"33 bytes":      long,
		"url alphabet":  url,
		"unpadded":      strings.TrimRight(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)), "="),
		"plain 32 text": "0123456789abcdef0123456789abcdef", // 32 chars but not 32 bytes once decoded
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			b, err := secretbox.New(in)
			if err == nil || b != nil {
				t.Fatalf("New(%q) = %v, %v; want an error", in, b, err)
			}
			if in != "" && strings.Contains(err.Error(), in) {
				t.Errorf("error echoes the key material: %q", err.Error())
			}
			if strings.Contains(err.Error(), "SECRETMARKER") {
				t.Errorf("error echoes the key material: %q", err.Error())
			}
		})
	}
}

func TestLast4(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"abcd", ""},
		{"12345678901", ""}, // 11 chars
		{"123456789012", "9012"},
		{"sk-ant-api03-abcdef1234", "1234"},
		{"éééééééééééé", "éééé"}, // 12 runes, 24 bytes: counts characters
		{"ééééééééééé", ""},      // 11 runes
	}
	for _, c := range cases {
		if got := secretbox.Last4(c.in); got != c.want {
			t.Errorf("Last4(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
