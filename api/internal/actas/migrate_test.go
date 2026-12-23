package actas

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	regularrp "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go/generated"
)

// fakeHome is the ApplicationKeys service of a home domain. It checks each
// signed request with the SDK, as the server does.
type fakeHome struct {
	t        *testing.T
	instance regularrp.InstanceRef
	keys     []regularrp.ApplicationKeyRef
	revoked  []api.ApplicationKeyRevocation
	failAdd  int // fail the add with this number (1 = first)
	adds     int
}

func (h *fakeHome) GetApplicationKeys(context.Context, api.GetApplicationKeysRequest) (api.GetApplicationKeysResponse, error) {
	out := api.GetApplicationKeysResponse{Revocations: h.revoked}
	for _, k := range h.keys {
		raw, err := api.EncodeApplicationKeyAttestation(api.ApplicationKeyAttestation{
			SubjectUserId: h.instance.SubjectUserID, SubjectDomain: h.instance.SubjectDomain,
			ApplicationId: h.instance.ApplicationID, InstanceId: h.instance.InstanceID,
			KeyId: k.KeyID, KeyUsage: k.KeyUsage, Algorithm: k.Algorithm, PublicKey: k.PublicKey, Fingerprint: k.Fingerprint,
			KeyCreatedAt: k.CreatedAt, KeyExpiresAt: k.ExpiresAt, AttestedAt: k.CreatedAt, AttestationExpiresAt: k.ExpiresAt,
		})
		if err != nil {
			h.t.Fatal(err)
		}
		out.Keys = append(out.Keys, api.SignedApplicationKeyAttestation{Attestation: raw})
	}
	return out, nil
}

func (h *fakeHome) StartKeyChallenge(context.Context, api.StartApplicationKeyChallengeRequest) (api.StartApplicationKeyChallengeResponse, error) {
	c := make([]byte, 32)
	return api.StartApplicationKeyChallengeResponse{ChallengeId: "c", Challenge: &c, ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (h *fakeHome) AddKey(_ context.Context, req api.AddApplicationKeyRequest) (api.AddApplicationKeyResponse, error) {
	h.adds++
	if h.adds == h.failAdd {
		return api.AddApplicationKeyResponse{}, errors.New("connection lost")
	}
	a, err := regularrp.VerifyAddition(req.Request, h.keys, h.instance, time.Now(), 60)
	if err != nil {
		return api.AddApplicationKeyResponse{}, err
	}
	h.keys = append(h.keys, keyRef(a.KeyId, a.Algorithm, a.PublicKey))
	return api.AddApplicationKeyResponse{}, nil
}

func (h *fakeHome) RevokeKey(_ context.Context, req api.RevokeApplicationKeyRequest) (api.RevokeApplicationKeyResponse, error) {
	if err := regularrp.VerifyRevocation(req.Revocation, h.keys, h.instance); err != nil {
		return api.RevokeApplicationKeyResponse{}, err
	}
	h.revoked = append(h.revoked, req.Revocation)
	return api.RevokeApplicationKeyResponse{}, nil
}

func keyRef(id string, alg api.KeyAlgorithm, pub []byte) regularrp.ApplicationKeyRef {
	return regularrp.ApplicationKeyRef{KeyID: id, KeyUsage: regularrp.KeyUsageSign, Algorithm: alg, PublicKey: pub,
		Fingerprint: regularrp.Fingerprint(pub), CreatedAt: time.Now().Add(-time.Hour), ExpiresAt: time.Now().Add(24 * time.Hour)}
}

// classicalFile writes a key file from before the post-quantum change: no
// algorithm field.
func classicalFile(t *testing.T) (string, *fakeHome) {
	t.Helper()
	k := AppKeys{Domain: "cal.example", UserID: "u", ApplicationID: "catalystcal", InstanceID: "i1"}
	h := &fakeHome{t: t, instance: regularrp.InstanceRef{SubjectUserID: "u", SubjectDomain: "cal.example", ApplicationID: "catalystcal", InstanceID: "i1"}}
	for i, id := range []string{"k1", "k2", "k3"} {
		seed := [32]byte{byte(i + 1)}
		pub, err := regularrp.SigningPublicKey(regularrp.AlgorithmEd25519, seed)
		if err != nil {
			t.Fatal(err)
		}
		k.SigningKeys = append(k.SigningKeys, SigningKey{KeyID: id, SeedHex: hex.EncodeToString(seed[:])})
		h.keys = append(h.keys, keyRef(id, regularrp.AlgorithmEd25519, pub))
	}
	path := filepath.Join(t.TempDir(), "app-keys.json")
	if err := WriteAppKeys(path, k); err != nil {
		t.Fatal(err)
	}
	return path, h
}

func TestMigrateAppKeys(t *testing.T) {
	path, home := classicalFile(t)
	before, _ := os.ReadFile(path)
	if k, err := LoadAppKeys(path); err != nil || !k.HasClassicalKeys() {
		t.Fatalf("old key file: %+v %v", k, err)
	}
	// The home domain fails after the first new key. The file must have
	// the seed of that key, or the key is lost.
	home.failAdd = 2
	_, err := MigrateAppKeys(context.Background(), home, path)
	if err == nil {
		t.Fatal("the failed addition gave no error")
	}
	if !regularrp.ClassicalAcceptedAt(time.Now()) {
		if after, _ := os.ReadFile(path); string(after) != string(before) {
			t.Fatal("the key file changed after the classical sunset")
		}
		return
	}
	k, err := LoadAppKeys(path)
	if err != nil || len(k.SigningKeys) != 6 {
		t.Fatalf("after the failure: %d keys, %v", len(k.SigningKeys), err)
	}

	res, err := MigrateAppKeys(context.Background(), home, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Added) != 2 || len(res.Revoked) != 3 || len(home.revoked) != 3 {
		t.Fatalf("added %v, revoked %v", res.Added, res.Revoked)
	}
	k, err = LoadAppKeys(path)
	if err != nil || len(k.SigningKeys) != 3 || k.HasClassicalKeys() {
		t.Fatalf("migrated file: %+v %v", k, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v %v", info.Mode(), err)
	}
	// Another run does nothing.
	if res, err := MigrateAppKeys(context.Background(), home, path); err != nil || len(res.Added)+len(res.Revoked) != 0 {
		t.Fatalf("second run: %+v %v", res, err)
	}
}

func TestGeneratedKeysArePostQuantum(t *testing.T) {
	k, err := GenerateAppKeys("cal.example", "u", "catalystcal", "i1")
	if err != nil {
		t.Fatal(err)
	}
	if k.HasClassicalKeys() || len(k.SigningKeys) != 3 {
		t.Fatalf("keys %+v", k.SigningKeys)
	}
	k.SigningKeys[0].Algorithm = "rsa"
	if _, err := k.Signers(); err == nil {
		t.Fatal("accepted an unknown algorithm")
	}
}
