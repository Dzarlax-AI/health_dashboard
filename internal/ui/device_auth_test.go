package ui

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func deviceForm() url.Values {
	sum := sha256.Sum256([]byte(strings.Repeat("v", 43)))
	return url.Values{"challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "state": {"synthetic&state"}, "name": {"<script>phone</script>"}, "scope": {"read"}}
}

func TestDeviceSignInPage(t *testing.T) {
	h, _, _ := cloudflareTestHandler()
	mux := http.NewServeMux()
	h.Register(mux)
	request := func(method string, v url.Values, token, origin, key string) *httptest.ResponseRecorder {
		path := "/auth/device"
		if method == "GET" {
			path += "?" + v.Encode()
		}
		r := httptest.NewRequest(method, path, strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if token != "" {
			r.Header.Set("Cf-Access-Jwt-Assertion", token)
		}
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		if key != "" {
			r.Header.Set("X-API-Key", key)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	form := deviceForm()
	for lang, copy := range deviceTexts {
		form.Set("lang", lang)
		w := request("GET", form, "jwt-a", "", "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), copy.Read) || !strings.Contains(w.Body.String(), "alice") ||
			strings.Contains(w.Body.String(), "<script>") || !strings.Contains(w.Body.String(), "&lt;script&gt;") ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Errorf("invalid %s confirmation, status %d", lang, w.Code)
		}
	}
	if request("GET", form, "", "", "").Code != 401 || request("GET", form, "jwt-a", "", "shared").Code != 401 {
		t.Fatal("must require Access alone")
	}
	for _, origin := range []string{"", "https://other.example.test", "null"} {
		if request("POST", form, "jwt-a", origin, "").Code != 403 {
			t.Fatal("bad origin accepted")
		}
	}
	for field, value := range map[string]string{"name": strings.Repeat("x", 65), "challenge": "plain", "code_challenge_method": "plain", "scope": "admin", "state": ""} {
		bad := deviceForm()
		bad.Set(field, value)
		if request("GET", bad, "jwt-a", "", "").Code != 400 {
			t.Errorf("accepted bad %s", field)
		}
	}
	methods := func() string {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/auth/methods", nil))
		return strings.TrimSpace(w.Body.String())
	}
	if methods() != `{"methods":["browser","manual"]}` {
		t.Fatal("browser method missing")
	}
	h.accessVerifier = nil
	if methods() != `{"methods":["manual"]}` || request("GET", form, "jwt-a", "", "").Code != 404 || request("POST", form, "jwt-a", h.accessOrigin, "").Code != 404 {
		t.Fatal("browser sign-in enabled without Access")
	}
	for _, input := range []string{"{", `{"code":"bad","verifier":"short"}`, "{}{}"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/auth/token", strings.NewReader(input)))
		if w.Code != 400 || w.Body.String() != "{\"error\":\"invalid device exchange\"}\n" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("inconsistent exchange error")
		}
	}
}
