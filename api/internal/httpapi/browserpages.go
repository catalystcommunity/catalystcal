package httpapi

import (
	"bytes"
	"crypto/rand"
	"html/template"
	"net/http"

	regularrp "github.com/catalystcommunity/linkkeys/sdks/regular-rp/go"
	log "github.com/sirupsen/logrus"
)

// The two pages of a LinkKeys sign-in. Post-quantum signed requests and
// sealed tokens are too large for URLs, so forms carry them.

// submitPage posts the signed request to the LinkKeys server at once. The
// button is for a browser with no JavaScript.
var submitPage = template.Must(template.New("submit").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>CatalystCal sign-in</title></head><body>
<form method="post" action="{{.Data.Action}}">
{{range $name, $values := .Data.Fields}}{{range $values}}<input type="hidden" name="{{$name}}" value="{{.}}">
{{end}}{{end}}<button type="submit">Continue to sign-in</button>
</form>
<script nonce="{{.Nonce}}">document.forms[0].submit();</script>
</body></html>
`))

// handoffPage gives the sealed token to the SPA in sessionStorage, then
// opens the SPA route of the same URL (webapp/src/pages/AuthCallback.ts).
// The SPA calls AuthService.complete from its own origin, so the browser
// sends the SameSite=Lax session cookie, which it does not send with the
// cross-site POST.
var handoffPage = template.Must(template.New("handoff").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>CatalystCal sign-in</title></head><body>
<noscript>CatalystCal needs JavaScript.</noscript>
<script nonce="{{.Nonce}}">
try { sessionStorage.setItem("catalystcal.auth.token", {{.Data}}); } catch (e) {}
location.replace(location.pathname + location.search);
</script>
</body></html>
`))

// writePage renders a page whose one inline script has a nonce. The policy
// has no form-action: browsers also apply it to the redirects after the
// form POST, and the LinkKeys server chooses those.
func writePage(w http.ResponseWriter, page *template.Template, data any) {
	nonce := rand.Text()
	var b bytes.Buffer
	if err := page.Execute(&b, struct {
		Nonce string
		Data  any
	}{nonce, data}); err != nil {
		log.WithError(err).Error("auth: render sign-in page failed")
		http.Error(w, "could not render the sign-in page", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; base-uri 'none'; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(b.Bytes())
}

// authCallback receives the form POST that LinkKeys makes the browser send
// after a sign-in. It does not open the token: AuthService.complete does.
func authCallback(w http.ResponseWriter, r *http.Request) {
	token, err := regularrp.CallbackEncryptedToken(r)
	if err != nil {
		log.WithError(err).Info("auth/callback: no sealed token")
		http.Error(w, "the sign-in callback has no encrypted_token", http.StatusBadRequest)
		return
	}
	writePage(w, handoffPage, token)
}
