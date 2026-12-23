package nodekey

import (
	"bytes"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testSeed is an arbitrary fixed seed.
var testSeed = bytes.Repeat([]byte{0x42}, SeedSize)

func TestFromSeedIsDeterministic(t *testing.T) {
	a, err := FromSeed(testSeed)
	if err != nil {
		t.Fatal(err)
	}
	b, err := FromSeed(testSeed)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Public().Equal(b.Public()) {
		t.Fatal("the same seed gave two different public keys")
	}
	if !bytes.Equal(a.Public().Bytes(), b.Public().Bytes()) {
		t.Fatal("the same seed gave two different public key encodings")
	}
	if len(a.Public().Bytes()) != PublicKeySize {
		t.Fatalf("public key has %d bytes, want %d", len(a.Public().Bytes()), PublicKeySize)
	}
	if !bytes.Equal(a.KEM().EncapsulationKey().Bytes(), b.KEM().EncapsulationKey().Bytes()) {
		t.Fatal("the same seed gave two different ML-KEM keys")
	}
	if !bytes.Equal(a.Seed(), testSeed) {
		t.Fatal("Seed does not return the seed the key was created from")
	}

	other := append([]byte(nil), testSeed...)
	other[0] ^= 1
	c, err := FromSeed(other)
	if err != nil {
		t.Fatal(err)
	}
	if a.Public().Equal(c.Public()) {
		t.Fatal("two seeds gave the same public key")
	}
	if bytes.Equal(a.KEM().EncapsulationKey().Bytes(), c.KEM().EncapsulationKey().Bytes()) {
		t.Fatal("two seeds gave the same ML-KEM key")
	}
}

func TestFromSeedRejectsWrongLength(t *testing.T) {
	for _, n := range []int{0, 32, SeedSize - 1, SeedSize + 1} {
		if _, err := FromSeed(make([]byte, n)); err == nil {
			t.Errorf("seed of %d bytes was accepted", n)
		}
	}
}

func TestSignVerify(t *testing.T) {
	key, err := FromSeed(testSeed)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("message")
	sig, err := key.Sign("test domain", msg)
	if err != nil {
		t.Fatal(err)
	}
	if len(sig) > MaxSignatureSize {
		t.Fatalf("signature has %d bytes, more than the maximum %d", len(sig), MaxSignatureSize)
	}
	pub := key.Public()
	if !pub.Verify("test domain", msg, sig) {
		t.Fatal("valid signature rejected")
	}
	if pub.Verify("other domain", msg, sig) {
		t.Fatal("signature accepted under another domain")
	}
	if pub.Verify("test domain", []byte("messagf"), sig) {
		t.Fatal("signature accepted for another message")
	}
	// The domain tag carries its length: moving bytes between the tag and
	// the message must not give the same signed input.
	if pub.Verify("test domai", append([]byte("n"), msg...), sig) {
		t.Fatal("signature accepted after moving a byte from the domain into the message")
	}
	bad := append([]byte(nil), sig...)
	bad[len(bad)/2] ^= 0x10
	if pub.Verify("test domain", msg, bad) {
		t.Fatal("modified signature accepted")
	}
	if pub.Verify("test domain", msg, nil) {
		t.Fatal("empty signature accepted")
	}
	if pub.Verify("test domain", msg, make([]byte, MaxSignatureSize+1)) {
		t.Fatal("oversized signature accepted")
	}

	// A second key does not verify the first key's signature.
	other, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if other.Public().Verify("test domain", msg, sig) {
		t.Fatal("signature accepted under another key")
	}

	// Signatures are randomized.
	sig2, err := key.Sign("test domain", msg)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(sig, sig2) {
		t.Fatal("two signatures of one message are equal")
	}
}

func TestParsePublicKey(t *testing.T) {
	key, err := FromSeed(testSeed)
	if err != nil {
		t.Fatal(err)
	}
	enc := key.Public().Bytes()
	pub, err := ParsePublicKey(enc)
	if err != nil {
		t.Fatal(err)
	}
	if !pub.Equal(key.Public()) {
		t.Fatal("decoded public key differs")
	}
	if _, err := ParsePublicKey(enc[:len(enc)-1]); err == nil {
		t.Fatal("truncated public key accepted")
	}
	if _, err := ParsePublicKey(append(append([]byte(nil), enc...), 0)); err == nil {
		t.Fatal("public key with a trailing byte accepted")
	}
	// A key of all zero coefficients is one of the weak keys the library refuses.
	zero := make([]byte, PublicKeySize)
	zero[0] = enc[0]
	if _, err := ParsePublicKey(zero); err == nil {
		t.Fatal("all-zero public key accepted")
	}

	var nilKey *PublicKey
	if nilKey.Verify("test domain", nil, nil) {
		t.Fatal("nil key verified a signature")
	}
	if nilKey.Equal(pub) || pub.Equal(nilKey) {
		t.Fatal("nil key equals a key")
	}
	if nilKey.Bytes() != nil {
		t.Fatal("nil key has an encoding")
	}
}

func TestKEM(t *testing.T) {
	key, err := FromSeed(testSeed)
	if err != nil {
		t.Fatal(err)
	}
	ek := key.KEM().EncapsulationKey()
	if len(ek.Bytes()) != KEMPublicKeySize {
		t.Fatalf("ML-KEM public key has %d bytes, want %d", len(ek.Bytes()), KEMPublicKeySize)
	}
	secret, ct, err := ek.Encapsulate()
	if err != nil {
		t.Fatal(err)
	}
	if len(ct) != KEMCiphertextSize || len(secret) != SharedKeySize {
		t.Fatalf("ciphertext has %d bytes and the secret %d, want %d and %d", len(ct), len(secret), KEMCiphertextSize, SharedKeySize)
	}
	got, err := key.KEM().Decapsulate(ct)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatal("decapsulation gave a different secret")
	}
}

func TestLoadSaveKey(t *testing.T) {
	key, err := FromSeed(testSeed)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "nodekey")
	if err := SaveKey(file, key); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("key file has permissions %o, want 600", perm)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != hex.EncodeToString(testSeed) {
		t.Fatalf("key file holds %q, want the hex seed", content)
	}
	loaded, err := LoadKey(file)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Public().Equal(key.Public()) {
		t.Fatal("loaded key differs from the saved one")
	}

	hexseed := hex.EncodeToString(testSeed)
	tests := []struct {
		content string
		wantErr string
	}{
		{hexseed + "\n", ""},
		{hexseed + "\r\n", ""},
		{hexseed + "\n\n\n", "key file too long"},
		{hexseed[:64], "key file too short"}, // the length of a secp256k1 key file
		{hexseed[:95], "key file too short"},
		{hexseed + "00", "invalid character"},
		{strings.Repeat("zz", SeedSize), "invalid hex character"},
		{"", "key file too short"},
	}
	for i, test := range tests {
		f := filepath.Join(dir, "k"+string(rune('a'+i)))
		if err := os.WriteFile(f, []byte(test.content), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := LoadKey(f)
		switch {
		case test.wantErr == "" && err != nil:
			t.Errorf("content %q: unexpected error %v", test.content, err)
		case test.wantErr != "" && err == nil:
			t.Errorf("content %q: no error, want %q", test.content, test.wantErr)
		case test.wantErr != "" && !strings.Contains(err.Error(), test.wantErr):
			t.Errorf("content %q: error %q, want %q", test.content, err, test.wantErr)
		}
	}
	if _, err := LoadKey(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Errorf("missing file: error %v, want a not-exist error", err)
	}
}

func TestHexToKey(t *testing.T) {
	if _, err := HexToKey(hex.EncodeToString(testSeed)); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{"", "00", hex.EncodeToString(testSeed) + "00", "xy", "0"} {
		if _, err := HexToKey(in); err == nil {
			t.Errorf("HexToKey(%q) succeeded", in)
		}
	}
}
