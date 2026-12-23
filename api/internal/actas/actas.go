// Package actas makes catalystcal a LinkKeys act-as AUDIENCE with the regular-RP
// Go SDK. It signs catalystcal's scope sets and verifies the credentials that
// grantee applications present to AuthService.exchange-act-as-credential.
//
// The services see only the Provider interface, so they are testable with a
// fake. Verifier is the SDK-backed Provider; its key material comes through
// the KeySource interface, so the SDK conformance vectors can drive it
// without a network.
package actas

import (
	"context"
	"crypto/sha256"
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

// RequestDigestInput is the text whose SHA-256 is the presentation request
// digest of exchange-act-as-credential (csil/catalystcal.csil).
const RequestDigestInput = "catalystcal/AuthService/exchange-act-as-credential"

// RequestDigest returns SHA-256(RequestDigestInput).
func RequestDigest() []byte {
	sum := sha256.Sum256([]byte(RequestDigestInput))
	return sum[:]
}

// ScopeDescriptions are the English descriptions catalystcal offers in its scope
// sets. The keys are the catalystcal Scope words.
var ScopeDescriptions = map[string]string{
	"calendars.read":   "See your calendars and event details, including private events.",
	"freebusy.read":    "See when you are busy and free.",
	"events.write":     "Create, change, and delete events as you.",
	"events.respond":   "Answer invitations as you.",
	"calendars.manage": "Change calendar settings, feeds, and sharing.",
}

// ScopeOrder is the order of entries in a scope set.
var ScopeOrder = []string{"calendars.read", "freebusy.read", "events.write", "events.respond", "calendars.manage"}

// Verified is an accepted credential, reduced to what catalystcal needs.
type Verified struct {
	GrantID string
	// SubjectUserID is the LinkKeys account id of the user at SubjectDomain.
	SubjectUserID string
	SubjectDomain string
	// Application names the grantee, for the audit log:
	// "<application_id>@<domain>" or "local-rp:<fingerprint>".
	Application string
	// Grantee names the grantee exactly: "<user_id>@<domain>/<application_id>"
	// or "local-rp:<fingerprint>".
	Grantee string
	// Scopes are the approved scopes that are catalystcal Scope words. Unknown
	// words are dropped.
	Scopes    []string
	ExpiresAt time.Time
	// Nonce is the presentation nonce (hex). The caller records it.
	Nonce string
}

// ScopeSetRequest names the grantee application that asks for a scope set.
type ScopeSetRequest struct {
	GranteeDomain        string
	GranteeUserID        string
	GranteeApplicationID string
	Languages            []string
	// Scopes are the scopes to offer. nil offers every scope. The set
	// lists them in ScopeOrder.
	Scopes []string
}

// Provider is what AuthService needs from act-as.
type Provider interface {
	// SignScopeSet returns CBOR(SignedActAsScopeSet).
	SignScopeSet(ctx context.Context, req ScopeSetRequest) ([]byte, error)
	// VerifyCredential checks CBOR(ActAsCredential). knownRevoked holds
	// grant ids the caller already knows are revoked.
	VerifyCredential(ctx context.Context, credential []byte, knownRevoked []string) (Verified, error)
	// RevokedGrants returns the ids among grantIDs that subjectDomain
	// revoked.
	RevokedGrants(ctx context.Context, subjectDomain string, grantIDs []string) ([]string, error)
	// MaxPresentationAge is how long a presentation nonce must be held.
	MaxPresentationAge() time.Duration
}

// KeySource supplies verified key material.
type KeySource interface {
	// OwnScopeSetKeys returns ALL attested keys of catalystcal's own instance,
	// including expired and revoked ones (AttestedKeyRefs).
	OwnScopeSetKeys(ctx context.Context, own api.ApplicationRef, instanceID string) ([]regularrp.ApplicationKeyRef, error)
	// GranteeInstanceKeys returns the usable keys of a grantee instance.
	GranteeInstanceKeys(ctx context.Context, ref regularrp.InstanceRef) ([]regularrp.ApplicationKeyRef, error)
	// DomainKeys returns the signing keys of a home domain, with its key
	// revocations applied.
	DomainKeys(ctx context.Context, domain string) ([]api.DomainPublicKey, error)
	// RevokedGrants returns the ids of grants with a verified revocation.
	RevokedGrants(ctx context.Context, domain string, grantIDs []string) ([]string, error)
}

// AppKeys is the JSON file named by CATALYSTCAL_ACT_AS_APP_KEYS_FILE: catalystcal's
// LinkKeys application identity and its signing keys.
type AppKeys struct {
	Domain        string       `json:"domain"`
	UserID        string       `json:"user_id"`
	ApplicationID string       `json:"application_id"`
	InstanceID    string       `json:"instance_id"`
	SigningKeys   []SigningKey `json:"signing_keys"`
}

// SigningKey is one signing key: its key id, its algorithm, and its 32-byte
// seed in hex.
type SigningKey struct {
	KeyID string `json:"key_id"`
	// Algorithm is AlgMLDSA65 or AlgEd25519. A file from before the
	// post-quantum change has no algorithm: its keys are Ed25519.
	Algorithm string `json:"algorithm,omitempty"`
	SeedHex   string `json:"seed_hex"`
}

// The algorithm names of the key file.
const (
	AlgMLDSA65 = "ml_dsa_65"
	AlgEd25519 = "ed25519"
)

func (k SigningKey) held() (regularrp.HeldApplicationKey, error) {
	out := regularrp.HeldApplicationKey{KeyID: k.KeyID, KeyUsage: regularrp.KeyUsageSign}
	if k.KeyID == "" {
		return out, errors.New("act-as signing key without key_id")
	}
	switch k.Algorithm {
	case AlgMLDSA65:
		out.Algorithm = regularrp.AlgorithmMlDsa65
	case AlgEd25519, "":
		out.Algorithm = regularrp.AlgorithmEd25519
	default:
		return out, fmt.Errorf("act-as signing key %q: unknown algorithm %q", k.KeyID, k.Algorithm)
	}
	seed, err := hex.DecodeString(k.SeedHex)
	if err != nil || len(seed) != len(out.Seed) {
		return out, fmt.Errorf("act-as signing key %q: seed_hex must be 32 bytes of hex", k.KeyID)
	}
	copy(out.Seed[:], seed)
	out.PublicKey, err = regularrp.SigningPublicKey(out.Algorithm, out.Seed)
	return out, err
}

// LoadAppKeys reads and checks the application key file that
// CATALYSTCAL_ACT_AS_APP_KEYS_FILE names (in the container:
// /run/secrets/catalystcal/act-as/app-keys.json). The file is JSON:
//
//	{
//	  "domain":         "catalystcal.example",              // LinkKeys domain of catalystcal's account
//	  "user_id":        "018f...",                   // that account's LinkKeys user id
//	  "application_id": "catalystcal",                      // catalystcal's application id
//	  "instance_id":    "catalystcal-prod-1",               // this enrolled instance
//	  "signing_keys": [                              // every CURRENT signing key
//	    {"key_id": "k-2026-12-1", "algorithm": "ml_dsa_65", "seed_hex": "<64 hex chars: the 32-byte seed>"}
//	  ]
//	}
//
// Every signing key signs each scope set, so one expired or revoked key
// does not break grants. Keep the file secret: the seeds are private keys.
func LoadAppKeys(path string) (AppKeys, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return AppKeys{}, fmt.Errorf("read act-as app keys: %w", err)
	}
	var k AppKeys
	if err := json.Unmarshal(raw, &k); err != nil {
		return AppKeys{}, fmt.Errorf("parse act-as app keys %s: %w", path, err)
	}
	if k.Domain == "" || k.UserID == "" || k.ApplicationID == "" || k.InstanceID == "" {
		return AppKeys{}, errors.New("act-as app keys need domain, user_id, application_id, and instance_id")
	}
	if len(k.SigningKeys) == 0 {
		return AppKeys{}, errors.New("act-as app keys need at least one signing key")
	}
	if _, err := k.Signers(); err != nil {
		return AppKeys{}, err
	}
	return k, nil
}

// Ref returns catalystcal's application reference.
func (k AppKeys) Ref() api.ApplicationRef {
	return api.ApplicationRef{SubjectUserId: k.UserID, SubjectDomain: strings.ToLower(k.Domain), ApplicationId: k.ApplicationID}
}

// Signers converts the keys for the SDK.
func (k AppKeys) Signers() ([]regularrp.ApplicationSigner, error) {
	held, err := k.held()
	if err != nil {
		return nil, err
	}
	out := make([]regularrp.ApplicationSigner, 0, len(held))
	for _, h := range held {
		out = append(out, h.Signer())
	}
	return out, nil
}

func (k AppKeys) held() ([]regularrp.HeldApplicationKey, error) {
	out := make([]regularrp.HeldApplicationKey, 0, len(k.SigningKeys))
	for _, sk := range k.SigningKeys {
		h, err := sk.held()
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, nil
}

// HasClassicalKeys reports whether a key is Ed25519. LinkKeys refuses
// Ed25519 signatures from 2027-01-21. MigrateAppKeys replaces the keys.
func (k AppKeys) HasClassicalKeys() bool {
	for _, sk := range k.SigningKeys {
		if sk.Algorithm != AlgMLDSA65 {
			return true
		}
	}
	return false
}

// Verifier is the SDK-backed Provider.
type Verifier struct {
	Own        api.ApplicationRef
	InstanceID string
	Signers    []regularrp.ApplicationSigner
	Keys       KeySource
	// Digest is the expected presentation request digest. Default:
	// RequestDigest().
	Digest      []byte
	MaxAge      time.Duration
	SkewSeconds int64
	// ScopeSetTTL is the life of a signed scope set. Default 24 hours.
	ScopeSetTTL time.Duration
	// Now is the clock. Default time.Now.
	Now func() time.Time
}

var _ Provider = (*Verifier)(nil)

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// MaxPresentationAge implements Provider.
func (v *Verifier) MaxPresentationAge() time.Duration { return v.MaxAge }

// SignScopeSet implements Provider. It offers req.Scopes, or every
// catalystcal scope when req.Scopes is nil.
func (v *Verifier) SignScopeSet(_ context.Context, req ScopeSetRequest) ([]byte, error) {
	if req.GranteeDomain == "" || req.GranteeUserID == "" || req.GranteeApplicationID == "" {
		return nil, errors.New("grantee_domain, grantee_user_id, and grantee_application_id are required")
	}
	now := v.now().UTC()
	ttl := v.ScopeSetTTL
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	offer, err := OfferedScopes(req.Scopes)
	if err != nil {
		return nil, err
	}
	entries := make([]api.ActAsScopeEntry, 0, len(offer))
	for _, s := range offer {
		d := ScopeDescriptions[s]
		entries = append(entries, api.ActAsScopeEntry{Scope: s, Description: &d})
	}
	lang := "en"
	set := api.ActAsScopeSet{
		Audience: v.Own,
		Grantee: api.GranteeRef{Application: &api.ApplicationRef{
			SubjectUserId: req.GranteeUserID,
			SubjectDomain: strings.ToLower(req.GranteeDomain),
			ApplicationId: req.GranteeApplicationID,
		}},
		Entries:   entries,
		Language:  &lang,
		IssuedAt:  now.Truncate(time.Second),
		ExpiresAt: now.Add(ttl).Truncate(time.Second),
	}
	signed, err := regularrp.SignScopeSet(set, v.InstanceID, v.Signers)
	if err != nil {
		return nil, err
	}
	return api.EncodeSignedActAsScopeSet(signed)
}

// VerifyCredential implements Provider: the SDK's audience checklist plus
// key resolution and a live revocation lookup.
func (v *Verifier) VerifyCredential(ctx context.Context, raw []byte, knownRevoked []string) (Verified, error) {
	cred, err := api.DecodeActAsCredential(raw)
	if err != nil {
		return Verified{}, fmt.Errorf("credential does not decode: %w", err)
	}
	grant, err := regularrp.DecodeGrant(cred.Grant)
	if err != nil {
		return Verified{}, err
	}
	signerInstance, err := regularrp.CredentialScopeSetSigner(cred)
	if err != nil {
		return Verified{}, err
	}
	ownKeys, err := v.Keys.OwnScopeSetKeys(ctx, v.Own, signerInstance)
	if err != nil {
		return Verified{}, fmt.Errorf("resolve own scope-set keys: %w", err)
	}
	var granteeKeys []regularrp.ApplicationKeyRef
	if inst, ok := regularrp.CredentialSignerInstance(cred); ok && grant.Grantee.Application != nil {
		app := grant.Grantee.Application
		granteeKeys, err = v.Keys.GranteeInstanceKeys(ctx, regularrp.InstanceRef{
			SubjectUserID: app.SubjectUserId,
			SubjectDomain: app.SubjectDomain,
			ApplicationID: app.ApplicationId,
			InstanceID:    inst,
		})
		if err != nil {
			return Verified{}, fmt.Errorf("resolve grantee keys: %w", err)
		}
	}
	domainKeys, err := v.Keys.DomainKeys(ctx, grant.SubjectDomain)
	if err != nil {
		return Verified{}, fmt.Errorf("resolve home domain keys: %w", err)
	}
	revoked := append([]string{}, knownRevoked...)
	live, err := v.Keys.RevokedGrants(ctx, grant.SubjectDomain, []string{grant.GrantId})
	if err != nil {
		return Verified{}, fmt.Errorf("resolve grant revocations: %w", err)
	}
	revoked = append(revoked, live...)
	digest := v.Digest
	if digest == nil {
		digest = RequestDigest()
	}
	skew := v.SkewSeconds
	if skew <= 0 {
		skew = 60
	}
	verified, err := regularrp.VerifyCredential(cred, regularrp.AudienceContext{
		OwnApplication:            v.Own,
		OwnScopeSetKeys:           ownKeys,
		IssuerDomainKeys:          domainKeys,
		GranteeInstanceKeys:       granteeKeys,
		ExpectedRequestDigest:     digest,
		RevokedGrantIDs:           revoked,
		MaxPresentationAgeSeconds: int64(v.MaxAge / time.Second),
		Now:                       v.now(),
		SkewSeconds:               skew,
		RevokedKeyPolicy:          regularrp.AcceptBeforeRevocation,
	})
	if err != nil {
		return Verified{}, err
	}
	return Verified{
		GrantID:       verified.GrantID,
		SubjectUserID: grant.UserId,
		SubjectDomain: strings.ToLower(grant.SubjectDomain),
		Application:   GranteeName(grant.Grantee),
		Grantee:       GranteeKey(grant.Grantee),
		Scopes:        MapScopes(verified.ApprovedScope),
		ExpiresAt:     verified.ExpiresAt.UTC(),
		Nonce:         hex.EncodeToString(verified.Nonce),
	}, nil
}

// RevokedGrants implements Provider.
func (v *Verifier) RevokedGrants(ctx context.Context, domain string, grantIDs []string) ([]string, error) {
	return v.Keys.RevokedGrants(ctx, domain, grantIDs)
}

// GranteeName is the audit name of a grantee.
// GranteeKey names a grantee with every field of its ApplicationRef, in
// the CATALYSTCAL_ALLOWED_APPLICATIONS form.
func GranteeKey(g api.GranteeRef) string {
	if a := g.Application; a != nil {
		return a.SubjectUserId + "@" + strings.ToLower(a.SubjectDomain) + "/" + a.ApplicationId
	}
	return GranteeName(g)
}

func GranteeName(g api.GranteeRef) string {
	if g.Application != nil {
		return g.Application.ApplicationId + "@" + strings.ToLower(g.Application.SubjectDomain)
	}
	if g.LocalRpDescriptorFingerprint != nil {
		return "local-rp:" + *g.LocalRpDescriptorFingerprint
	}
	return "unknown"
}

// OfferedScopes checks a requested scope list and returns it in
// ScopeOrder. nil means every scope. An empty list, an unknown word, or a
// repeated word is an error.
func OfferedScopes(requested []string) ([]string, error) {
	if requested == nil {
		return ScopeOrder, nil
	}
	if len(requested) == 0 {
		return nil, errors.New("scopes must not be empty")
	}
	want := map[string]bool{}
	for _, s := range requested {
		if _, ok := ScopeDescriptions[s]; !ok {
			return nil, fmt.Errorf("unknown scope %q", s)
		}
		if want[s] {
			return nil, fmt.Errorf("scope %q is repeated", s)
		}
		want[s] = true
	}
	out := make([]string, 0, len(want))
	for _, s := range ScopeOrder {
		if want[s] {
			out = append(out, s)
		}
	}
	return out, nil
}

// MapScopes keeps the approved scopes that are catalystcal Scope words, in the
// CSIL order, without duplicates.
func MapScopes(approved []string) []string {
	want := map[string]bool{}
	for _, s := range approved {
		want[s] = true
	}
	var out []string
	for _, s := range ScopeOrder {
		if want[s] {
			out = append(out, s)
		}
	}
	return out
}

// RPKeySource is the production KeySource: catalystcal's own LinkKeys RP over
// the SDK's pinned transport, with the SDK's CachedResolver for
// application keys.
type RPKeySource struct {
	Transport api.Transport
	Resolver  *regularrp.CachedResolver
}

// NewRPKeySource builds an RPKeySource over a transport.
func NewRPKeySource(t api.Transport) *RPKeySource {
	return &RPKeySource{Transport: t, Resolver: regularrp.NewCachedResolver(t, regularrp.CachedResolverOptions{})}
}

// OwnScopeSetKeys implements KeySource with AttestedKeyRefs (NOT
// UsableKeyRefs: a scope set signed before a key rotation must still
// verify).
func (r *RPKeySource) OwnScopeSetKeys(ctx context.Context, own api.ApplicationRef, instanceID string) ([]regularrp.ApplicationKeyRef, error) {
	res, err := r.Resolver.Resolve(ctx, regularrp.InstanceRef{
		SubjectUserID: own.SubjectUserId,
		SubjectDomain: own.SubjectDomain,
		ApplicationID: own.ApplicationId,
		InstanceID:    instanceID,
	}, nil)
	if err != nil {
		return nil, err
	}
	return res.Keys.AttestedKeyRefs(), nil
}

// GranteeInstanceKeys implements KeySource with UsableKeyRefs.
func (r *RPKeySource) GranteeInstanceKeys(ctx context.Context, ref regularrp.InstanceRef) ([]regularrp.ApplicationKeyRef, error) {
	res, err := r.Resolver.Resolve(ctx, ref, nil)
	if err != nil {
		return nil, err
	}
	return res.Keys.UsableKeyRefs(), nil
}

// DomainKeys implements KeySource through Rp/resolve-domain-keys. A key
// named by any revocation certificate in the response is dropped. That
// can only refuse more, never accept more, so it is safe without checking
// the certificate signatures here.
func (r *RPKeySource) DomainKeys(ctx context.Context, domain string) ([]api.DomainPublicKey, error) {
	resp, err := api.NewRpClient(r.Transport).ResolveDomainKeys(ctx, api.RpResolveDomainKeysRequest{Domain: domain})
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(resp.Domain, domain) {
		return nil, errors.New("RP domain-key response names another domain")
	}
	revoked := map[string]bool{}
	for _, c := range resp.Revocations {
		revoked[c.TargetKeyId] = true
	}
	var out []api.DomainPublicKey
	for _, k := range resp.Keys {
		if !revoked[k.KeyId] {
			out = append(out, k)
		}
	}
	return out, nil
}

// RevokedGrants implements KeySource with the SDK's verified lookup.
func (r *RPKeySource) RevokedGrants(ctx context.Context, domain string, grantIDs []string) ([]string, error) {
	var out []string
	for start := 0; start < len(grantIDs); start += regularrp.MaxRevocationLookupIDs {
		chunk := grantIDs[start:min(start+regularrp.MaxRevocationLookupIDs, len(grantIDs))]
		revs, err := regularrp.ResolveGrantRevocations(ctx, r.Transport, domain, chunk)
		if err != nil {
			return nil, err
		}
		for _, rv := range revs {
			out = append(out, rv.GrantId)
		}
	}
	return out, nil
}
