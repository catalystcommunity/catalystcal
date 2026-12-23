// Package linkkeys is the client for the linkkeys RP service. The api uses it
// to sign sign-in requests, decrypt the IDP's sealed token, verify signed
// assertions, and fetch released claims. The api never touches private keys;
// the RP holds them.
//
// The LinkKeys SDK carries the calls: CSIL-RPC over TCP and TLS 1.3, with
// the hybrid X25519MLKEM768 key exchange. The TLS certificate proves
// nothing. The server proves a pinned ML-DSA domain key over the TLS
// channel (Handshake/bind) before the SDK sends a request. TCPClient
// implements the services.PKIClient surface
// (SignRequest/DecryptToken/VerifyAssertion) plus the userinfo-fetch op
// (FetchUserInfo).
package linkkeys

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	regularrp "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go/generated"
)

// DefaultTCPPort is linkkeys' default CSIL-RPC/TCP port (liblinkkeys::dns::
// DEFAULT_TCP_PORT). Used when a discovered or configured endpoint omits one.
const DefaultTCPPort = "4987"

// TCPConfig configures a TCPClient. Addr and Fingerprints are optional: when
// empty they are discovered from DNS off Domain (the IDP identity domain) via
// the _linkkeys_apis / _linkkeys TXT records linkkeys publishes.
type TCPConfig struct {
	Domain string // default identity domain (DNS discovery root for the RP endpoint)
	APIKey string // RP API key, presented in the envelope auth field
	// ApplicationID is the expected application ID in the verified assertion.
	ApplicationID string
	Addr          string        // optional host:port override (else DNS-discovered)
	Fingerprints  []string      // optional fp= values of the server's domain keys (else DNS-discovered)
	Timeout       time.Duration // one complete call; the SDK default when zero
}

// TCPClient speaks CSIL-RPC to linkkeys' Rp service over TCP+TLS. It is safe
// for concurrent use: each call opens, uses, and closes its own connection
// (logins are infrequent, so a per-call dial keeps the client stateless and
// avoids managing idle/half-open pooled sockets).
type TCPClient struct {
	addr   string
	apiKey string
	appID  string
	domain string
	// pinDomain is the domain whose DNS record gave the pins. It is empty
	// when the configuration gave them.
	pinDomain string
	timeout   time.Duration
	rpc       atomic.Pointer[regularrp.PinnedRpcTransport]
}

// Assertion mirrors the relevant fields of linkkeys' IdentityAssertion.
// Unknown fields are ignored on decode.
type Assertion struct {
	UserID      string    `cbor:"user_id"`
	Domain      string    `cbor:"domain"`
	Audience    string    `cbor:"audience"`
	Nonce       string    `cbor:"nonce"`
	IssuedAt    time.Time `cbor:"issued_at"`
	ExpiresAt   time.Time `cbor:"expires_at"`
	DisplayName string    `cbor:"display_name,omitempty"`
	// AuthorizedClaims is the set of claim_types the user's consent + the IDP's
	// policy released to us for this redemption — the negotiated grant. The
	// claim VALUES come from FetchUserInfo; this is just which were allowed.
	AuthorizedClaims []string `cbor:"authorized_claims,omitempty"`
}

// UserInfo is linkkeys' Rp.userinfo-fetch / Identity UserInfo response: the
// identity plus the claims released for this RP. Richer than an assertion,
// which only carries a display name.
type UserInfo struct {
	UserID      string  `cbor:"user_id"`
	Domain      string  `cbor:"domain"`
	DisplayName string  `cbor:"display_name"`
	Claims      []Claim `cbor:"claims"`
}

// Claim is one released claim. We decode the addressable fields; signatures and
// other metadata on the wire are ignored.
type Claim struct {
	ClaimID    string `cbor:"claim_id"`
	ClaimType  string `cbor:"claim_type"`
	ClaimValue []byte `cbor:"claim_value"`
}

// ClaimValues flattens the released claims into a claim_type → value map. Claim
// values are opaque bytes on the wire; the well-known identity claims
// (display_name, email, avatar_url, handle, website, ...) are UTF-8 text, so we
// expose them as strings. Returns nil when no claims were released. The linkkeys
// server already scopes Claims to the authorized set, so every entry here is one
// the user/policy actually granted.
func (u *UserInfo) ClaimValues() map[string]string {
	if u == nil || len(u.Claims) == 0 {
		return nil
	}
	out := make(map[string]string, len(u.Claims))
	for _, c := range u.Claims {
		if c.ClaimType == "" {
			continue
		}
		out[c.ClaimType] = string(c.ClaimValue)
	}
	return out
}

// NewTCPClient builds a TCPClient. It gets the endpoint and the pins from
// DNS when cfg does not have them.
func NewTCPClient(cfg TCPConfig) (*TCPClient, error) {
	addr := strings.TrimSpace(cfg.Addr)
	if addr == "" {
		if cfg.Domain == "" {
			return nil, fmt.Errorf("linkkeys tcp: no addr and no domain to discover from")
		}
		discovered, err := discoverEndpoint(cfg.Domain)
		if err != nil {
			return nil, fmt.Errorf("linkkeys tcp: endpoint discovery for %q: %w", cfg.Domain, err)
		}
		addr = discovered
	}
	addr = ensurePort(addr, DefaultTCPPort)
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("linkkeys tcp: bad addr %q: %w", addr, err)
	}
	c := &TCPClient{addr: addr, apiKey: cfg.APIKey, appID: cfg.ApplicationID, domain: cfg.Domain, timeout: cfg.Timeout}

	fingerprints := normalizeFingerprints(cfg.Fingerprints)
	if len(fingerprints) == 0 {
		if cfg.Domain == "" {
			return nil, fmt.Errorf("linkkeys tcp: no fingerprints and no domain to discover from (set CATALYSTCAL_LINKKEYS_TCP_FINGERPRINTS)")
		}
		discovered, err := discoverFingerprints(cfg.Domain)
		if err != nil {
			return nil, fmt.Errorf("linkkeys tcp: fingerprint discovery for %q: %w", cfg.Domain, err)
		}
		fingerprints, c.pinDomain = discovered, cfg.Domain
	}
	t, err := c.newTransport(fingerprints)
	if err != nil {
		return nil, fmt.Errorf("linkkeys tcp: %w", err)
	}
	c.rpc.Store(t)
	return c, nil
}

// CatalystCalClaims is what catalystcal asks for at each sign-in. catalystcal sends it with each
// request, because one LinkKeys RP can serve many applications and its own
// RP_CLAIMS_CONFIG is often empty. Without a request, LinkKeys releases no
// claims: the user then has no handle, and other people cannot find them by
// handle.
//
// handle is required. Shares and delegations find people by handle, and
// LinkKeys reopens consent for a person with an earlier grant only when a
// required claim is missing. A new optional claim is approved silently and
// never released. When the person has no handle yet, the consent screen
// asks for one. A person who declines the handle cannot sign in.
var CatalystCalClaims = api.ClaimRequest{
	Required: []api.RequestedClaim{
		{ClaimType: "handle", Datatype: api.ClaimValueTypeText},
	},
	Optional: []api.RequestedClaim{
		{ClaimType: "display_name", Datatype: api.ClaimValueTypeText},
		{ClaimType: "email", Datatype: api.ClaimValueTypeEmail},
	},
}

// SignRequest asks the RP to sign an AuthRequest bound to callbackURL + nonce.
// The RP derives the application identity from its API-key account.
func (c *TCPClient) SignRequest(callbackURL, nonce string) (string, error) {
	out, err := api.NewRpClient(c).SignRequest(context.Background(), api.RpSignRequest{
		CallbackUrl: callbackURL, Nonce: nonce, RequestedClaims: &CatalystCalClaims,
	})
	return out.SignedRequest, err
}

// DecryptToken decrypts the encrypted token returned to the callback.
func (c *TCPClient) DecryptToken(encryptedToken string) (string, error) {
	out, err := api.NewRpClient(c).DecryptToken(context.Background(), api.RpDecryptRequest{EncryptedToken: encryptedToken})
	return out.SignedAssertion, err
}

// VerifyAssertion checks the signature through the RP and the configured application ID.
func (c *TCPClient) VerifyAssertion(signedAssertion, expectedDomain string) (*Assertion, error) {
	out, err := api.NewRpClient(c).VerifyAssertion(context.Background(), api.RpVerifyRequest{
		SignedAssertion: signedAssertion, ExpectedDomain: expectedDomain,
	})
	if err != nil {
		return nil, err
	}
	if !out.Verified {
		return nil, fmt.Errorf("linkkeys: assertion rejected by RP")
	}
	a := out.Assertion
	if c.appID != "" && a.Application.ApplicationId != c.appID {
		return nil, fmt.Errorf("linkkeys: assertion names a different application")
	}
	result := &Assertion{UserID: a.UserId, Domain: a.Domain, Audience: a.Audience, Nonce: a.Nonce,
		IssuedAt: a.IssuedAt, ExpiresAt: a.ExpiresAt, AuthorizedClaims: a.AuthorizedClaims}
	if a.DisplayName != nil {
		result.DisplayName = *a.DisplayName
	}
	return result, nil
}

// FetchUserInfo redeems an assertion for the user's released claims.
func (c *TCPClient) FetchUserInfo(token, domain, apiBase string) (*UserInfo, error) {
	if domain == "" {
		domain = c.domain
	}
	out, err := api.NewRpClient(c).UserinfoFetch(context.Background(), api.RpUserInfoRequest{
		Token: token, ApiBase: apiBase, Domain: domain,
	})
	if err != nil {
		return nil, err
	}
	info := &UserInfo{UserID: out.UserId, Domain: out.Domain, DisplayName: out.DisplayName}
	for _, claim := range out.Claims {
		info.Claims = append(info.Claims, Claim{ClaimID: claim.ClaimId, ClaimType: claim.ClaimType, ClaimValue: claim.ClaimValue})
	}
	return info, nil
}

// Call and CallReply implement the generated client's api.Transport.
func (c *TCPClient) Call(ctx context.Context, service, op string, payload []byte) ([]byte, error) {
	reply, err := c.CallReply(ctx, service, op, payload)
	return reply.Payload, err
}

// CallReply sends one request over a new channel-bound connection. When the
// pins came from DNS and the server proves a key that is not in them, it
// reads DNS again and tries one more time, so that a LinkKeys key change
// needs no restart. The request is not sent before the proof is good, so
// the second try cannot repeat it.
func (c *TCPClient) CallReply(ctx context.Context, service, op string, payload []byte) (api.WireReply, error) {
	reply, err := c.rpc.Load().CallReply(ctx, service, op, payload)
	var binding *regularrp.ChannelBindingError
	if c.pinDomain != "" && errors.As(err, &binding) {
		if fps, derr := discoverFingerprints(c.pinDomain); derr == nil {
			if t, terr := c.newTransport(fps); terr == nil {
				c.rpc.Store(t)
				reply, err = t.CallReply(ctx, service, op, payload)
			}
		}
	}
	if err != nil {
		return api.WireReply{}, fmt.Errorf("linkkeys tcp: %s/%s at %s: %w", service, op, c.addr, err)
	}
	return reply, nil
}

func (c *TCPClient) newTransport(fingerprints []string) (*regularrp.PinnedRpcTransport, error) {
	return regularrp.NewPinnedRpcTransport(regularrp.PinnedRpcTransportOptions{
		TCPAddress: c.addr, Fingerprints: fingerprints, Domain: c.pinDomain,
		APIKey: c.apiKey, RequestTimeout: c.timeout,
	})
}

// discoverEndpoint reads _linkkeys_apis.<domain> TXT and returns the tcp=
// host[:port] linkkeys advertises for CSIL-RPC clients.
func discoverEndpoint(domain string) (string, error) {
	txts, err := LookupTXT("_linkkeys_apis." + domain)
	if err != nil {
		return "", err
	}
	for _, txt := range txts {
		fields := parseLinkkeysTXT(txt)
		if fields == nil {
			continue
		}
		if tcp := fields["tcp"]; tcp != "" {
			return tcp, nil
		}
	}
	return "", fmt.Errorf("no tcp= endpoint in _linkkeys_apis.%s TXT", domain)
}

// discoverFingerprints reads _linkkeys.<domain> TXT and returns the published
// fp= domain key fingerprints (the trust anchor).
func discoverFingerprints(domain string) ([]string, error) {
	txts, err := LookupTXT("_linkkeys." + domain)
	if err != nil {
		return nil, err
	}
	for _, txt := range txts {
		if !strings.Contains(txt, "v=lk1") {
			continue
		}
		var fps []string
		for _, tok := range strings.Fields(txt) {
			if v, ok := strings.CutPrefix(tok, "fp="); ok && v != "" {
				fps = append(fps, strings.ToLower(v))
			}
		}
		if len(fps) > 0 {
			return fps, nil
		}
	}
	return nil, fmt.Errorf("no fp= fingerprints in _linkkeys.%s TXT", domain)
}

// parseLinkkeysTXT parses a `v=lk1 k=v k=v` linkkeys TXT record into a map,
// returning nil for records that aren't lk1. Repeated keys keep the first.
func parseLinkkeysTXT(txt string) map[string]string {
	if !strings.Contains(txt, "v=lk1") {
		return nil
	}
	out := map[string]string{}
	for _, tok := range strings.Fields(txt) {
		k, v, ok := strings.Cut(tok, "=")
		if !ok {
			continue
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return out
}

// ensurePort appends :defaultPort to a host that lacks one.
func ensurePort(addr, defaultPort string) string {
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(addr, defaultPort)
}

func normalizeFingerprints(in []string) []string {
	var out []string
	for _, fp := range in {
		fp = strings.ToLower(strings.TrimSpace(fp))
		if fp != "" {
			out = append(out, fp)
		}
	}
	return out
}
