package httpapi

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/catalystcommunity/catalystcal/api/internal/csil"
	"github.com/catalystcommunity/catalystcal/api/internal/linkkeys"
)

// fakePKI is the RP. It records the sign-request and returns a fixed
// assertion from verify-assertion.
type fakePKI struct {
	callback, nonce string
	verifiedFor     string
	assertion       linkkeys.Assertion
}

func (f *fakePKI) SignRequest(callbackURL, nonce string) (string, error) {
	f.callback, f.nonce = callbackURL, nonce
	return "signed-req", nil
}

func (f *fakePKI) DecryptToken(string) (string, error) { return "signed-assertion", nil }

func (f *fakePKI) VerifyAssertion(_, expectedDomain string) (*linkkeys.Assertion, error) {
	f.verifiedFor = expectedDomain
	a := f.assertion
	a.Nonce = f.nonce
	return &a, nil
}

func loginEnv(t *testing.T) (*env, *fakePKI) {
	e := newEnv(t)
	pki := &fakePKI{}
	e.deps.PKI = pki
	e.deps.Cfg.CallbackURL = "https://cal.example/auth/callback"
	e.deps.Cfg.LinkkeysIDPDomain = "home.example"
	e.deps.Cfg.LinkkeysIDPURL = "https://lk.home.example"
	e.deps.Cfg.LinkkeysRPDomain = "home.example"
	e.deps.Cfg.AllowedDomains = []string{"home.example", "friend.example"}
	old := linkkeys.LookupTXT
	t.Cleanup(func() { linkkeys.LookupTXT = old })
	linkkeys.LookupTXT = func(name string) ([]string, error) {
		if name == "_linkkeys_apis.friend.example" {
			return []string{"v=lk1 tcp=idp.friend.example https=idp.friend.example"}, nil
		}
		return nil, errors.New("no such host")
	}
	return e, pki
}

// getStart calls auth/start and does not follow a redirect.
func getStart(t *testing.T, e *env, identity string) (*http.Response, string) {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(e.srv.URL + "/api/v1/auth/start?identity=" + url.QueryEscape(identity))
	if err != nil {
		t.Fatal(err)
	}
	return resp, readBody(t, resp)
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// startLogin returns the form page that posts the signed request.
func startLogin(t *testing.T, e *env, identity string) string {
	t.Helper()
	resp, body := getStart(t, e, identity)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("auth/start %q: %d", identity, resp.StatusCode)
	}
	wantPagePolicy(t, resp, body)
	return body
}

// wantPagePolicy checks that the page allows only its own script and no
// cache keeps it.
func wantPagePolicy(t *testing.T, resp *http.Response, body string) {
	t.Helper()
	csp := resp.Header.Get("Content-Security-Policy")
	m := regexp.MustCompile(`script-src 'nonce-([^']+)'`).FindStringSubmatch(csp)
	if m == nil || !strings.Contains(body, `<script nonce="`+m[1]+`">`) || strings.Contains(csp, "form-action") {
		t.Fatalf("policy %q does not match the page:\n%s", csp, body)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control %q", resp.Header.Get("Cache-Control"))
	}
}

func wantContains(t *testing.T, body string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(body, p) {
			t.Fatalf("no %s in:\n%s", p, body)
		}
	}
}

func TestAuthStartPostsToTheIdentityDomain(t *testing.T) {
	e, pki := loginEnv(t)
	wantContains(t, startLogin(t, e, "Tod@Friend.Example"),
		`<form method="post" action="https://idp.friend.example/auth/authorize">`,
		`name="signed_request" value="signed-req"`, `name="username" value="Tod"`)
	if pki.callback != "https://cal.example/auth/callback?domain=friend.example" {
		t.Fatalf("callback = %s", pki.callback)
	}
	// The configured IDP domain uses the configured URL, not DNS.
	wantContains(t, startLogin(t, e, "myuser@home.example"), `action="https://lk.home.example/auth/authorize"`)
}

func TestAuthCallbackHandsTheTokenToTheSPA(t *testing.T) {
	e, _ := loginEnv(t)
	post := func(form url.Values) (*http.Response, string) {
		resp, err := http.PostForm(e.srv.URL+"/auth/callback?domain=friend.example", form)
		if err != nil {
			t.Fatal(err)
		}
		return resp, readBody(t, resp)
	}
	resp, body := post(url.Values{"encrypted_token": {`tok_-1</script><script>alert(1)`}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("callback: %d", resp.StatusCode)
	}
	wantPagePolicy(t, resp, body)
	wantContains(t, body, `sessionStorage.setItem("catalystcal.auth.token", "tok_-1`)
	if strings.Contains(body, "<script>alert") {
		t.Fatalf("the token is not escaped:\n%s", body)
	}
	if resp, _ := post(url.Values{}); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("callback with no token: %d", resp.StatusCode)
	}
}

func TestAuthStartRefusesBadAndDisallowedNames(t *testing.T) {
	e, pki := loginEnv(t)
	for _, id := range []string{"tod@stranger.example", "not a login"} {
		resp, _ := getStart(t, e, id)
		loc, err := resp.Location()
		if err != nil {
			t.Fatalf("%q: %d %v", id, resp.StatusCode, err)
		}
		if loc.Path != "/login" || loc.Query().Get("login_error") == "" || loc.Query().Get("identity") != id {
			t.Fatalf("%q: redirect = %s", id, loc)
		}
	}
	if pki.callback != "" {
		t.Fatalf("sign-request was made for a refused name: %s", pki.callback)
	}
}

func TestCompleteVerifiesAgainstTheCallbackDomain(t *testing.T) {
	e, pki := loginEnv(t)
	startLogin(t, e, "tod@friend.example")
	pki.assertion = linkkeys.Assertion{UserID: "u-tod", Domain: "friend.example", Audience: "home.example"}

	domain := "friend.example"
	resp := must(t, call(e.client(), "AuthService", "complete", csil.CompleteRequest{EncryptedToken: "tok", Domain: &domain},
		csil.EncodeCompleteRequest, csil.DecodeLoginResponse))
	if pki.verifiedFor != "friend.example" || resp.User.Domain != "friend.example" {
		t.Fatalf("verified for %q, user %+v", pki.verifiedFor, resp.User)
	}

	// An assertion from another domain than the callback names is refused.
	startLogin(t, e, "tod@friend.example")
	pki.assertion.Domain = "home.example"
	var r resulter = call(e.client(), "AuthService", "complete", csil.CompleteRequest{EncryptedToken: "tok", Domain: &domain},
		csil.EncodeCompleteRequest, csil.DecodeLoginResponse)
	wantCode(t, r, 401)

	// A domain that the server does not accept is refused before the RP call.
	pki.verifiedFor = ""
	other := "stranger.example"
	r = call(e.client(), "AuthService", "complete", csil.CompleteRequest{EncryptedToken: "tok", Domain: &other},
		csil.EncodeCompleteRequest, csil.DecodeLoginResponse)
	wantCode(t, r, 403)
	if pki.verifiedFor != "" {
		t.Fatalf("verify-assertion ran for a refused domain")
	}
}
