package tlsutil

import (
	"path/filepath"
	"testing"
)

func TestEnsureBundlePersistenceAndSAS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "certs")
	b1, err := EnsureBundle(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(b1.ServerFingerprint) != 64 || len(b1.CAFingerprint) != 64 || len(b1.SASCode) != 6 {
		t.Fatalf("unexpected bundle fields: %+v", b1)
	}
	// Second load reuses existing CA and cert with identical fingerprint
	b2, err := EnsureBundle(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b1.CAFingerprint != b2.CAFingerprint || b1.ServerFingerprint != b2.ServerFingerprint {
		t.Fatalf("expected stable fingerprints across reloads")
	}
	if DeriveSAS(b1.ServerFingerprint, "dev_1") != DeriveSAS(b2.ServerFingerprint, "dev_1") {
		t.Fatalf("SAS derivation must be deterministic")
	}
}
