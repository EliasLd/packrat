package repack_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/EliasLd/packrat/internal/repack"
)

// canned answers an API-shaped body for any request.
func canned(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchPasteSurfacesTheServiceMessage(t *testing.T) {
	body, err := json.Marshal(map[string]any{"status": 1, "id": "abc", "message": "Paste not found."})
	if err != nil {
		t.Fatal(err)
	}
	srv := canned(t, body)

	_, err = repack.FetchPaste(context.Background(), srv.Client(), srv.URL+"/?abc#SomeKeySomeKeySomeKeySomeKeySomeKey1")
	if err == nil || !strings.Contains(err.Error(), "Paste not found.") {
		t.Fatalf("FetchPaste() error = %v, want the service message", err)
	}
}

func TestFetchPasteRejectsNonHTTPTargets(t *testing.T) {
	_, err := repack.FetchPaste(context.Background(), http.DefaultClient, "ftp://example.com/paste")
	if err == nil || !strings.Contains(err.Error(), "not an http(s) URL") {
		t.Fatalf("FetchPaste() error = %v, want the plain URL complaint", err)
	}
}

func TestFetchPasteCarriesTheStagePrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := repack.FetchPaste(context.Background(), srv.Client(), srv.URL+"/?abc#SomeKeySomeKeySomeKeySomeKeySomeKey1")
	if err == nil || !strings.HasPrefix(err.Error(), "fetch paste:") {
		t.Fatalf("FetchPaste() error = %v, want the fetch paste stage prefix", err)
	}
}
