package ui

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAuthPagesRenderFormsAndEscapeMessages(t *testing.T) {
	w := httptest.NewRecorder()
	writeLoginPage(w, `<script>alert(1)</script>`, true)
	body := w.Body.String()
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("content type = %q", ct)
	}
	for _, want := range []string{`name="username"`, `name="password"`, `method="POST"`, `&lt;script&gt;`} {
		if !strings.Contains(body, want) {
			t.Fatalf("multi-user login page missing %q", want)
		}
	}
	if strings.Contains(body, "<script>") {
		t.Fatal("login error message was not escaped")
	}

	w = httptest.NewRecorder()
	writeLoginPage(w, "", false)
	if body := w.Body.String(); strings.Contains(body, `name="username"`) || !strings.Contains(body, `name="password"`) {
		t.Fatal("single-user login page must only ask for a password")
	}

	w = httptest.NewRecorder()
	writeSetupPage(w, "Invalid setup token.")
	body = w.Body.String()
	for _, want := range []string{`name="setup_token"`, `name="username"`, `name="email"`, `name="password"`, `name="confirm"`, "Invalid setup token."} {
		if !strings.Contains(body, want) {
			t.Fatalf("setup page missing %q", want)
		}
	}
}
