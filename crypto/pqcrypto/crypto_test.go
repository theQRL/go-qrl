package pqcrypto

import (
	"errors"
	"testing"

	"github.com/theQRL/go-qrl/common"
	cryptomldsa87 "github.com/theQRL/go-qrllib/crypto/ml_dsa_87"
	walletmldsa87 "github.com/theQRL/go-qrllib/wallet/ml_dsa_87"
)

// TestMLDSA87VerifySignatureRejectsZeroT1Key checks that transaction signature
// verification refuses a public key whose t1 component is all zero. Such keys
// are universally forgeable (any party can produce a valid signature for any
// message), so they must never authenticate a sender.
func TestMLDSA87VerifySignatureRejectsZeroT1Key(t *testing.T) {
	wallet, err := walletmldsa87.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("zero-t1 key test")
	realSig, err := wallet.Sign(msg)
	if err != nil {
		t.Fatal(err)
	}
	realPK := wallet.GetPK()
	ok, err := MLDSA87VerifySignatureWithDefaultDescriptor(realSig[:], msg, realPK[:])
	if err != nil || !ok {
		t.Fatalf("real key round-trip: ok=%v err=%v", ok, err)
	}

	for _, rho := range []byte{0x00, 0xab} {
		pk := make([]byte, cryptomldsa87.CRYPTO_PUBLIC_KEY_BYTES)
		for i := 0; i < cryptomldsa87.SEED_BYTES; i++ {
			pk[i] = rho
		}
		ok, err := MLDSA87VerifySignatureWithDefaultDescriptor(realSig[:], msg, pk)
		if ok {
			t.Fatalf("rho=%#x: zero-t1 public key was accepted", rho)
		}
		if err == nil {
			t.Fatalf("rho=%#x: expected the key constructor to reject a zero-t1 public key", rho)
		}
	}
}

func TestMLDSA87VerifyAndDeriveAddress(t *testing.T) {
	w, err := walletmldsa87.NewWallet()
	if err != nil {
		t.Fatal(err)
	}
	msg := make([]byte, DigestLength)
	copy(msg, "verify-and-derive-test")
	sig, err := w.Sign(msg)
	if err != nil {
		t.Fatal(err)
	}
	pk := w.GetPK()
	desc := w.GetDescriptor().ToDescriptor()
	wantAddr := common.Address(w.GetAddress())

	gotAddr, err := MLDSA87VerifyAndDeriveAddress(sig[:], msg, pk[:], desc)
	if err != nil {
		t.Fatalf("valid signature failed: %v", err)
	}
	if gotAddr != wantAddr {
		t.Fatalf("address mismatch: got %x, want %x", gotAddr, wantAddr)
	}

	// Bad signature length
	if _, err := MLDSA87VerifyAndDeriveAddress(sig[:len(sig)-1], msg, pk[:], desc); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("short sig: got %v, want ErrBadSignature", err)
	}

	// Tampered signature
	badSig := sig
	badSig[0] ^= 0xff
	if _, err := MLDSA87VerifyAndDeriveAddress(badSig[:], msg, pk[:], desc); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("tampered sig: got %v, want ErrBadSignature", err)
	}

	// Invalid descriptor
	badDesc := desc
	badDesc[1] = 0x01
	if _, err := MLDSA87VerifyAndDeriveAddress(sig[:], msg, pk[:], badDesc); err == nil {
		t.Fatal("expected error for invalid descriptor")
	}

	// Weak public key (zero t1)
	weakPK := make([]byte, cryptomldsa87.CRYPTO_PUBLIC_KEY_BYTES)
	if _, err := MLDSA87VerifyAndDeriveAddress(sig[:], msg, weakPK, desc); err == nil {
		t.Fatal("expected error for weak public key")
	}
}

func BenchmarkMLDSA87VerifySignature(b *testing.B) {
	w, err := walletmldsa87.NewWallet()
	if err != nil {
		b.Fatal(err)
	}
	msg := make([]byte, DigestLength)
	sig, err := w.Sign(msg)
	if err != nil {
		b.Fatal(err)
	}
	pk := w.GetPK()
	desc := w.GetDescriptor().ToDescriptor()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		ok, err := MLDSA87VerifySignature(sig[:], msg, pk[:], desc)
		if err != nil || !ok {
			b.Fatalf("verify failed: ok=%v err=%v", ok, err)
		}
	}
}
