package linkkeys

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math/big"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/catalystcommunity/catalystcal/api/internal/transport"
	regularrp "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go"
	api "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go/generated"
	"github.com/fxamacker/cbor/v2"
)

func TestParseLinkkeysTXT(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		txt  string
		want map[string]string
	}{
		{"apis", "v=lk1 tcp=idp.example:4987 https=idp.example/api", map[string]string{"v": "lk1", "tcp": "idp.example:4987", "https": "idp.example/api"}},
		{"no-port", "v=lk1 tcp=idp.example", map[string]string{"v": "lk1", "tcp": "idp.example"}},
		{"repeated-key-keeps-first", "v=lk1 tcp=a tcp=b", map[string]string{"v": "lk1", "tcp": "a"}},
		{"not-lk1", "v=spf1 include:_spf.google.com", nil},
		{"junk", "totally unrelated text", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseLinkkeysTXT(tc.txt); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("parseLinkkeysTXT(%q) = %v, want %v", tc.txt, got, tc.want)
			}
		})
	}
}

func TestEnsurePort(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"idp.example":      "idp.example:4987",
		"idp.example:9000": "idp.example:9000",
		"127.0.0.1":        "127.0.0.1:4987",
	}
	for in, want := range cases {
		if got := ensurePort(in, DefaultTCPPort); got != want {
			t.Errorf("ensurePort(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTCPClient_SignRequest_RoundTrip(t *testing.T) {
	t.Parallel()
	recvd := make(chan *transport.RpcRequest, 1)
	appIDs := make(chan map[string]any, 2)
	handler := func(req *transport.RpcRequest) transport.HandlerOutcome {
		recvd <- req
		if req.Service != "Rp" || req.Op != "sign-request" {
			return transport.Transport(transport.StatusUnknownServiceOrOp, "bad route")
		}
		if req.Auth == nil || *req.Auth != "secret-key" {
			return transport.Transport(transport.StatusUnauthenticated, "bad auth")
		}
		in, err := api.DecodeRpSignRequest(req.Payload)
		if err != nil || in.RequestedClaims == nil {
			return transport.Transport(transport.StatusInternal, "invalid sign request")
		}
		var raw map[string]any
		if err := cbor.Unmarshal(req.Payload, &raw); err != nil {
			return transport.Transport(transport.StatusInternal, err.Error())
		}
		appIDs <- raw
		var handle bool
		for _, c := range in.RequestedClaims.Required {
			handle = handle || (c.ClaimType == "handle" && c.Datatype == api.ClaimValueTypeText)
		}
		if !handle {
			return transport.Transport(transport.StatusInternal, "requested_claims must ask for handle")
		}
		b, _ := cbor.Marshal(map[string]string{"signed_request": "signed:" + in.CallbackUrl + ":" + in.Nonce})
		return transport.Reply("RpSignResponse", b)
	}
	addr, fp := startTestRPCServer(t, handler)

	c, err := NewTCPClient(TCPConfig{Addr: addr, Fingerprints: []string{fp}, APIKey: "secret-key"})
	if err != nil {
		t.Fatalf("NewTCPClient: %v", err)
	}

	got, err := c.SignRequest("https://app/callback", "nonce-123")
	if err != nil {
		t.Fatalf("SignRequest: %v", err)
	}
	if want := "signed:https://app/callback:nonce-123"; got != want {
		t.Fatalf("SignRequest = %q, want %q", got, want)
	}
	req := <-recvd
	if req.Service != "Rp" || req.Op != "sign-request" {
		t.Fatalf("envelope routed to %s/%s, want Rp/sign-request", req.Service, req.Op)
	}
	// The RP gets the application ID from the caller account.
	if raw := <-appIDs; raw["application_id"] != nil {
		t.Fatalf("application_id = %v, want absent", raw["application_id"])
	}

	c, err = NewTCPClient(TCPConfig{Addr: addr, Fingerprints: []string{fp}, APIKey: "secret-key", ApplicationID: "catalystcal"})
	if err != nil {
		t.Fatalf("NewTCPClient: %v", err)
	}
	if _, err := c.SignRequest("https://app/callback", "nonce-456"); err != nil {
		t.Fatalf("SignRequest: %v", err)
	}
	<-recvd
	if raw := <-appIDs; raw["application_id"] != nil {
		t.Fatalf("application_id = %v, want absent", raw["application_id"])
	}
}

func TestTCPClient_VerifyAssertion_RoundTrip(t *testing.T) {
	t.Parallel()
	handler := func(req *transport.RpcRequest) transport.HandlerOutcome {
		var in struct {
			SignedAssertion string `cbor:"signed_assertion"`
			ExpectedDomain  string `cbor:"expected_domain"`
		}
		_ = cbor.Unmarshal(req.Payload, &in)
		name := "Ada"
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		b, err := api.EncodeRpVerifyResponse(api.RpVerifyResponse{Verified: true, Assertion: api.IdentityAssertion{
			UserId: "u1", Domain: in.ExpectedDomain, Audience: "rp.example", Nonce: "n1", DisplayName: &name,
			IssuedAt: at, ExpiresAt: at.Add(10 * time.Minute), AuthorizedClaims: []string{"email"},
			Application: api.ApplicationRef{ApplicationId: "catalystcal", SubjectDomain: "rp.example", SubjectUserId: "owner"},
		}})
		if err != nil {
			return transport.Transport(transport.StatusInternal, err.Error())
		}
		return transport.Reply("RpVerifyResponse", b)
	}
	addr, fp := startTestRPCServer(t, handler)
	c, err := NewTCPClient(TCPConfig{Addr: addr, Fingerprints: []string{fp}, APIKey: "k", ApplicationID: "catalystcal"})
	if err != nil {
		t.Fatalf("NewTCPClient: %v", err)
	}
	a, err := c.VerifyAssertion("signed-blob", "idp.example")
	if err != nil {
		t.Fatalf("VerifyAssertion: %v", err)
	}
	if a.UserID != "u1" || a.Domain != "idp.example" || a.DisplayName != "Ada" {
		t.Fatalf("assertion decoded wrong: %+v", a)
	}
	c.appID = "other-app"
	if _, err := c.VerifyAssertion("signed-blob", "idp.example"); err == nil {
		t.Fatal("accepted an assertion for another application")
	}
}

func TestTCPClient_VerifyAssertion_RejectedWhenUnverified(t *testing.T) {
	t.Parallel()
	handler := func(req *transport.RpcRequest) transport.HandlerOutcome {
		b, err := api.EncodeRpVerifyResponse(api.RpVerifyResponse{Verified: false})
		if err != nil {
			return transport.Transport(transport.StatusInternal, err.Error())
		}
		return transport.Reply("RpVerifyResponse", b)
	}
	addr, fp := startTestRPCServer(t, handler)
	c, _ := NewTCPClient(TCPConfig{Addr: addr, Fingerprints: []string{fp}})
	if _, err := c.VerifyAssertion("x", "y"); err == nil {
		t.Fatal("expected error when verified=false, got nil")
	}
}

func TestTCPClient_FetchUserInfo_RoundTrip(t *testing.T) {
	t.Parallel()
	handler := func(req *transport.RpcRequest) transport.HandlerOutcome {
		if req.Op != "userinfo-fetch" {
			return transport.Transport(transport.StatusUnknownServiceOrOp, "bad op")
		}
		var in struct {
			Token   string `cbor:"token"`
			APIBase string `cbor:"api_base"`
			Domain  string `cbor:"domain"`
		}
		_ = cbor.Unmarshal(req.Payload, &in)
		if in.APIBase != "https://idp.example" || in.Domain != "idp.example" {
			return transport.Transport(transport.StatusInternal, "unexpected request fields")
		}
		b, err := api.EncodeUserInfo(api.UserInfo{UserId: "u1", Domain: in.Domain, DisplayName: "Ada Lovelace",
			Claims: []api.Claim{{ClaimId: "c1", ClaimType: "email", ClaimValue: []byte("ada@example.com")}},
		})
		if err != nil {
			return transport.Transport(transport.StatusInternal, err.Error())
		}
		return transport.Reply("UserInfo", b)
	}
	addr, fp := startTestRPCServer(t, handler)
	c, _ := NewTCPClient(TCPConfig{Addr: addr, Fingerprints: []string{fp}, Domain: "idp.example"})

	info, err := c.FetchUserInfo("tok", "", "https://idp.example") // empty domain falls back to client domain
	if err != nil {
		t.Fatalf("FetchUserInfo: %v", err)
	}
	if info.DisplayName != "Ada Lovelace" {
		t.Fatalf("display name = %q", info.DisplayName)
	}
	if len(info.Claims) != 1 || info.Claims[0].ClaimType != "email" || string(info.Claims[0].ClaimValue) != "ada@example.com" {
		t.Fatalf("claims decoded wrong: %+v", info.Claims)
	}
}

func signOnly(calls *atomic.Int32) func(*transport.RpcRequest) transport.HandlerOutcome {
	return func(*transport.RpcRequest) transport.HandlerOutcome {
		calls.Add(1)
		b, _ := cbor.Marshal(map[string]string{"signed_request": "x"})
		return transport.Reply("RpSignResponse", b)
	}
}

func TestTCPClient_FingerprintMismatchFails(t *testing.T) {
	var calls atomic.Int32
	addr, _ := startTestRPCServer(t, signOnly(&calls))
	c, err := NewTCPClient(TCPConfig{Addr: addr, Fingerprints: []string{strings.Repeat("0", 64)}, Domain: testDomain})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SignRequest("cb", "n"); err == nil {
		t.Fatal("accepted a server key that is not pinned")
	}
	if calls.Load() != 0 {
		t.Fatal("the request, with its API key, went to a server that is not proven")
	}
}

// A LinkKeys key change must not need a restart when the pins come from DNS.
func TestTCPClient_ReadsNewPinsFromDNS(t *testing.T) {
	var calls atomic.Int32
	addr, fp := startTestRPCServer(t, signOnly(&calls))
	published := strings.Repeat("0", 64)
	old := LookupTXT
	t.Cleanup(func() { LookupTXT = old })
	LookupTXT = func(name string) ([]string, error) {
		if name != "_linkkeys."+testDomain {
			return nil, errors.New("no such host")
		}
		return []string{"v=lk1 fp=" + published}, nil
	}
	c, err := NewTCPClient(TCPConfig{Addr: addr, Domain: testDomain})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SignRequest("cb", "n"); err == nil {
		t.Fatal("accepted a server key that DNS does not list")
	}
	published = fp
	if _, err := c.SignRequest("cb", "n"); err != nil {
		t.Fatalf("after the DNS change: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("the server got %d requests, want 1", calls.Load())
	}
}

// --- test helpers ---

const testDomain = "idp.example"

// startTestRPCServer runs a LinkKeys-like TCP server: a throwaway TLS
// certificate, a channel binding with a new ML-DSA-65 domain key, then
// CSIL-RPC calls to handler. It returns the address and the fingerprint of
// the domain key.
func startTestRPCServer(t *testing.T, handler func(*transport.RpcRequest) transport.HandlerOutcome) (addr, fingerprint string) {
	t.Helper()
	certKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &certKey.PublicKey, certKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, seed, fp, err := regularrp.NewSigningKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	signer := regularrp.NewApplicationGranteeSigner("test", regularrp.ApplicationSigner{KeyID: "k", Algorithm: regularrp.AlgorithmMlDsa65, PrivateKeyBytes: seed[:]})

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: certKey}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	serve := func(conn *tls.Conn) {
		defer conn.Close()
		if conn.Handshake() != nil {
			return
		}
		state := conn.ConnectionState()
		srv := transport.NewRpcServer(transport.NewStreamCarrier(conn))
		bound := false
		for {
			served, err := srv.ServeOne(func(req *transport.RpcRequest) transport.HandlerOutcome {
				if bound {
					return handler(req)
				}
				if req.Service != "Handshake" || req.Op != "bind" {
					return transport.Transport(transport.StatusUnauthenticated, "the first frame must be Handshake/bind")
				}
				bound = true
				exporter, err := state.ExportKeyingMaterial(regularrp.ChannelBindingExporterLabel, nil, regularrp.ChannelBindingExporterLen)
				if err != nil {
					return transport.Transport(transport.StatusInternal, err.Error())
				}
				proof, err := signer.Prove(regularrp.BindingPayload(testDomain, api.ChannelBindingRoleServer, exporter))
				if err != nil {
					return transport.Transport(transport.StatusInternal, err.Error())
				}
				b, err := api.EncodeChannelBindResponse(api.ChannelBindResponse{ServerProof: api.ChannelBindingProof{
					Domain: testDomain, Role: api.ChannelBindingRoleServer, Algorithm: regularrp.AlgorithmMlDsa65,
					PublicKey: pub, Signature: proof.Signature.Signature,
				}})
				if err != nil {
					return transport.Transport(transport.StatusInternal, err.Error())
				}
				return transport.Reply("ChannelBindResponse", b)
			})
			if err != nil || !served {
				return
			}
		}
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serve(conn.(*tls.Conn))
		}
	}()
	return ln.Addr().String(), fp
}
