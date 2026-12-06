package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLogRequestsOmitsQueryString(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(old) })
	h := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/health?token=synthetic-query-secret", nil))
	got := output.String()
	if strings.Contains(got, "synthetic-query-secret") {
		t.Fatalf("request logger exposed query secret: %s", got)
	}
	if !strings.Contains(got, "POST /health ") {
		t.Fatalf("missing useful request path: %s", got)
	}
}
