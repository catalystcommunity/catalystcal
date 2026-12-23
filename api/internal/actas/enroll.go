package actas

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	regularrp "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go/generated"
)

// KeyLifetime is the key life that enrollment asks for. The home domain
// can attest a shorter one (APPLICATION_KEY_MAX_LIFETIME_SECONDS).
const KeyLifetime = 365 * 24 * time.Hour

// RenewInterval is how often the server renews its attestations. The home
// domain gives a new attestation only when less than half of its life
// (24 hours by default) is left, so a renewal every 6 hours is a read.
const RenewInterval = 6 * time.Hour

// GenerateAppKeys makes a key file with three new ML-DSA-65 signing keys. An
// instance needs two keys for each later key operation, and three keys
// let two revoke the third.
func GenerateAppKeys(domain, userID, applicationID, instanceID string) (AppKeys, error) {
	k := AppKeys{Domain: strings.ToLower(domain), UserID: userID, ApplicationID: applicationID, InstanceID: instanceID}
	if domain == "" || userID == "" || applicationID == "" || instanceID == "" {
		return AppKeys{}, errors.New("domain, user id, application id, and instance id are required")
	}
	stamp := time.Now().UTC().Format("2006-01")
	for i := range 3 {
		_, seed, _, err := regularrp.NewSigningKeyPair()
		if err != nil {
			return AppKeys{}, err
		}
		k.SigningKeys = append(k.SigningKeys, SigningKey{KeyID: fmt.Sprintf("k-%s-%d", stamp, i+1), Algorithm: AlgMLDSA65, SeedHex: hex.EncodeToString(seed[:])})
	}
	return k, nil
}

// WriteAppKeys writes a new key file with mode 0600. It does not replace a
// file that exists.
func WriteAppKeys(path string, k AppKeys) error {
	return writeKeyFile(path, os.O_EXCL, k)
}

// replaceAppKeys replaces the key file in one step: after a crash, the file
// has the old keys or the new keys, never a part.
func replaceAppKeys(path string, k AppKeys) error {
	tmp := path + ".new"
	if err := writeKeyFile(tmp, os.O_TRUNC, k); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func writeKeyFile(path string, flag int, k AppKeys) error {
	b, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|flag, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// MigrateAppKeys replaces the Ed25519 keys in the file at path with
// ML-DSA-65 keys at the home domain. The old keys sign for the new keys, and
// then the new keys revoke the old keys. It saves the new seeds before it
// sends them. After an error, run it again: it continues. It does nothing
// when the file has no Ed25519 key.
func MigrateAppKeys(ctx context.Context, s regularrp.ApplicationKeyService, path string) (regularrp.PostQuantumMigrationResult, error) {
	k, err := LoadAppKeys(path)
	if err != nil {
		return regularrp.PostQuantumMigrationResult{}, err
	}
	held, err := k.held()
	if err != nil {
		return regularrp.PostQuantumMigrationResult{}, err
	}
	return regularrp.MigrateToPostQuantum(ctx, s, regularrp.PostQuantumMigration{
		Instance: regularrp.InstanceRef{
			SubjectUserID: k.UserID, SubjectDomain: k.Ref().SubjectDomain, ApplicationID: k.ApplicationID, InstanceID: k.InstanceID,
		},
		Keys:        held,
		KeyLifetime: KeyLifetime,
		Save: func(keys []regularrp.HeldApplicationKey) error {
			next := k
			next.SigningKeys = make([]SigningKey, 0, len(keys))
			for _, h := range keys {
				alg := AlgEd25519
				if h.Algorithm == regularrp.AlgorithmMlDsa65 {
					alg = AlgMLDSA65
				}
				next.SigningKeys = append(next.SigningKeys, SigningKey{KeyID: h.KeyID, Algorithm: alg, SeedHex: hex.EncodeToString(h.Seed[:])})
			}
			return replaceAppKeys(path, next)
		},
	})
}

func (k AppKeys) challenge(ctx context.Context, c *api.ApplicationKeysClient, purpose api.ApplicationKeyChallengePurpose, key regularrp.HeldApplicationKey) (api.StartApplicationKeyChallengeResponse, error) {
	ch, err := c.StartKeyChallenge(ctx, api.StartApplicationKeyChallengeRequest{
		SubjectUserId: k.UserID, ApplicationId: k.ApplicationID, InstanceId: k.InstanceID,
		Purpose: purpose, KeyUsage: key.KeyUsage, Algorithm: key.Algorithm, PublicKey: key.PublicKey,
	})
	if err != nil {
		return ch, fmt.Errorf("start %v challenge: %w", purpose, err)
	}
	if ch.Challenge == nil {
		return ch, errors.New("the home domain gave no signing challenge")
	}
	return ch, nil
}

// Enroll does the initial enrollment of the instance at the home domain:
// every key proves possession, and the account approves the instance. t
// must carry the API key of the account (k.UserID); the home domain takes
// the subject from that key.
func Enroll(ctx context.Context, t api.Transport, k AppKeys) error {
	held, err := k.held()
	if err != nil {
		return err
	}
	if len(held) < 2 {
		return errors.New("enrollment needs at least two signing keys")
	}
	c := api.NewApplicationKeysClient(t)
	signed := make([]api.SignedApplicationKeyAddition, 0, len(held))
	for _, p := range held {
		ch, err := k.challenge(ctx, c, api.ApplicationKeyChallengePurposeAdd, p)
		if err != nil {
			return err
		}
		signer := p.Signer()
		add, err := regularrp.SignAddition(api.ApplicationKeyAddition{
			SubjectUserId: k.UserID, SubjectDomain: k.Ref().SubjectDomain, ApplicationId: k.ApplicationID, InstanceId: k.InstanceID,
			KeyId: p.KeyID, KeyUsage: p.KeyUsage, Algorithm: p.Algorithm, PublicKey: p.PublicKey, Fingerprint: p.Fingerprint(),
			RequestedKeyLifetimeSeconds: int64(KeyLifetime / time.Second), ChallengeId: ch.ChallengeId, Challenge: *ch.Challenge,
			RequestedAt: time.Now().UTC().Truncate(time.Second), ExpiresAt: ch.ExpiresAt,
		}, nil, &signer)
		if err != nil {
			return err
		}
		signed = append(signed, add)
	}
	resp, err := api.NewAccountClient(t).EnrollApplicationInstance(ctx, api.EnrollApplicationInstanceRequest{
		ApplicationId: k.ApplicationID, InstanceId: k.InstanceID, Keys: signed,
	})
	if err != nil {
		return fmt.Errorf("enroll: %w", err)
	}
	if resp.SubjectUserId != k.UserID || resp.ApplicationId != k.ApplicationID || resp.InstanceId != k.InstanceID ||
		resp.SubjectDomain != k.Ref().SubjectDomain || len(resp.Attestations) != len(signed) {
		return fmt.Errorf("the home domain enrolled %s@%s/%s instance %s with %d attestations; the key file names another identity",
			resp.SubjectUserId, resp.SubjectDomain, resp.ApplicationId, resp.InstanceId, len(resp.Attestations))
	}
	return nil
}

// RenewAttestations renews the attestation of every signing key with a
// proof of possession. No API key is needed. It tries every key and
// returns the first error.
func RenewAttestations(ctx context.Context, t api.Transport, k AppKeys) error {
	held, err := k.held()
	if err != nil {
		return err
	}
	c := api.NewApplicationKeysClient(t)
	var first error
	for _, p := range held {
		if err := k.renewOne(ctx, c, p); err != nil && first == nil {
			first = fmt.Errorf("renew %s: %w", p.KeyID, err)
		}
	}
	return first
}

func (k AppKeys) renewOne(ctx context.Context, c *api.ApplicationKeysClient, p regularrp.HeldApplicationKey) error {
	ch, err := k.challenge(ctx, c, api.ApplicationKeyChallengePurposeRenew, p)
	if err != nil {
		return err
	}
	signer := p.Signer()
	req, err := regularrp.SignRenewal(api.ApplicationKeyRenewal{
		SubjectUserId: k.UserID, SubjectDomain: k.Ref().SubjectDomain, ApplicationId: k.ApplicationID, InstanceId: k.InstanceID,
		KeyId: p.KeyID, ChallengeId: ch.ChallengeId, Challenge: *ch.Challenge,
		RequestedAt: time.Now().UTC().Truncate(time.Second), ExpiresAt: ch.ExpiresAt,
	}, nil, &signer)
	if err != nil {
		return err
	}
	_, err = c.RenewAttestation(ctx, api.RenewApplicationKeyAttestationRequest{Request: req})
	return err
}
