package api

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/google/uuid"
)

// testCSRFOriginCheck (RMM-07): cookie-authenticated state-changing
// requests must come from the dashboard's own origin and carry JSON;
// API tokens and reads are unaffected. alpha holds a logged-in session
// with org.manage.
//
// The probe is PATCH /customers/{unknown id}: 404 means the request got
// past the CSRF checks into the handler, 403 that it was refused, and it
// changes nothing either way.
func testCSRFOriginCheck(t *testing.T, base string, alpha *client) {
	t.Helper()
	probe := "/api/v1/customers/" + uuid.NewString()
	jsonBody := `{"name":"csrf probe"}`

	// raw sends exactly the given headers with alpha's cookies (bypassing
	// the test client's automatic Origin) and returns the status.
	raw := func(c *http.Client, method, path, ct, body string, hdr map[string]string, host string) int {
		t.Helper()
		req, err := http.NewRequest(method, base+path, bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		if host != "" {
			// The jar keys cookies on the effective host; attach alpha's
			// session cookie by hand when the Host header is overridden.
			req.Host = host
			if c.Jar != nil {
				for _, ck := range c.Jar.Cookies(req.URL) {
					req.AddCookie(ck)
				}
			}
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	cookies := &http.Client{Jar: alpha.http.Jar}
	check := func(name string, got, want int) {
		t.Helper()
		if got != want {
			t.Errorf("csrf: %s: got %d want %d", name, got, want)
		}
	}
	const ctJSON = "application/json"

	// Same origin: accepted.
	check("same-origin Origin", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": base}, ""), 404)
	check("Sec-Fetch-Site same-origin", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Sec-Fetch-Site": "same-origin"}, ""), 404)
	check("JSON with charset", raw(cookies, "PATCH", probe, "application/json; charset=utf-8", jsonBody, map[string]string{"Origin": base}, ""), 404)
	// Behind nginx: the origin comes from X-Forwarded-Proto/-Host.
	check("forwarded origin", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{
		"Origin": "https://rmm.example.test:8443", "X-Forwarded-Proto": "https", "X-Forwarded-Host": "rmm.example.test:8443",
	}, "server:8080"), 404)
	check("host origin", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": "http://rmm.example.test"}, "rmm.example.test"), 404)

	// Other origins: refused, including a sibling sub-domain on the same
	// site (which SameSite=Lax would let through).
	check("cross-site Origin", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": "https://evil.example"}, ""), 403)
	check("sibling sub-domain", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": "http://customer.example.test"}, "rmm.example.test"), 403)
	check("other port", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": "http://rmm.example.test:8081"}, "rmm.example.test"), 403)
	check("scheme mismatch", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": "https://rmm.example.test"}, "rmm.example.test"), 403)
	check("Sec-Fetch-Site same-site", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{
		"Sec-Fetch-Site": "same-site", "Origin": "http://rmm.example.test"}, "rmm.example.test"), 403)
	check("Origin null", raw(cookies, "PATCH", probe, ctJSON, jsonBody, map[string]string{"Origin": "null"}, ""), 403)
	check("no Origin", raw(cookies, "PATCH", probe, ctJSON, jsonBody, nil, ""), 403)
	check("cross-origin DELETE", raw(cookies, "DELETE", probe, "", "", map[string]string{"Origin": "https://evil.example"}, ""), 403)

	// An HTML form can only post urlencoded, multipart or text/plain.
	check("text/plain body", raw(cookies, "PATCH", probe, "text/plain", jsonBody, map[string]string{"Origin": base}, ""), 415)
	check("no content type", raw(cookies, "PATCH", probe, "", jsonBody, map[string]string{"Origin": base}, ""), 415)
	check("form body", raw(cookies, "PATCH", probe, "application/x-www-form-urlencoded", "name=x", map[string]string{"Origin": base}, ""), 415)

	// Reads are unaffected.
	check("cross-origin GET", raw(cookies, "GET", "/api/v1/customers", "", "", map[string]string{"Origin": "https://evil.example"}, ""), 200)

	// The multipart release upload is covered by the origin check.
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "rmmagent")
	_, _ = fw.Write([]byte("x"))
	mw.Close()
	check("cross-origin upload", raw(cookies, "POST", "/api/v1/agent-releases/"+uuid.NewString()+"/binary",
		mw.FormDataContentType(), mp.String(), map[string]string{"Origin": "https://evil.example"}, ""), 403)

	// Login and logout are checked too (login CSRF; forced logout).
	anon := &http.Client{}
	check("cross-origin login", raw(anon, "POST", "/api/v1/auth/login", ctJSON,
		`{"email":"owner@alpha.test","password":"alpha-owner-pass-1"}`, map[string]string{"Origin": "https://evil.example"}, ""), 403)
	check("login without Origin", raw(anon, "POST", "/api/v1/auth/login", ctJSON,
		`{"email":"owner@alpha.test","password":"alpha-owner-pass-1"}`, nil, ""), 403)
	check("text/plain login", raw(anon, "POST", "/api/v1/auth/login", "text/plain",
		`{"email":"owner@alpha.test","password":"alpha-owner-pass-1"}`, map[string]string{"Origin": base}, ""), 415)
	check("cross-origin logout", raw(cookies, "POST", "/api/v1/auth/logout", "", "", map[string]string{"Origin": "https://evil.example"}, ""), 403)
	alpha.get(t, "/api/v1/auth/me", 200) // still logged in

	// API tokens are not ambient credentials: no Origin needed, and a
	// foreign one doesn't matter.
	tok := alpha.post(t, "/api/v1/api-tokens", obj{"name": "csrf", "permissions": []string{"org.read", "org.manage"}}, 201)
	bearer := &http.Client{}
	auth := map[string]string{"Authorization": "Bearer " + tok["token"].(string)}
	check("bearer without Origin", raw(bearer, "PATCH", probe, ctJSON, jsonBody, auth, ""), 404)
	auth["Origin"] = "https://evil.example"
	check("bearer with foreign Origin", raw(bearer, "PATCH", probe, ctJSON, jsonBody, auth, ""), 404)
	auth["Origin"] = ""
	check("bearer text/plain", raw(bearer, "PATCH", probe, "text/plain", jsonBody, auth, ""), 415)
	alpha.req(t, "DELETE", "/api/v1/api-tokens/"+tok["id"].(string), nil, 204)
}
