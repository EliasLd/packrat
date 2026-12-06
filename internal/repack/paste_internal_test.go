package repack

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// zeldaPasteURL is the real, public mirror paste for the Zelda Ocarina of
// Time repack: a whole production paste decrypts in production-data tests.
const zeldaPasteURL = "https://paste.fitgirl-repacks.site/?a3e7aad518945c96#CRa9FaHTM7bdoPGfXe5k5QA4dGJfWmtwGRFw9XG7GAC8"

// sealPaste builds the PrivateBin API answer for one markdown paste with a
// fixed salt and IV, exactly the way the privatebin.js client would.
func sealPaste(t *testing.T, fragment, content, format string) []byte {
	t.Helper()
	envelope, err := json.Marshal(map[string]string{"paste": content})
	if err != nil {
		t.Fatal(err)
	}
	return sealBody(t, fragment, envelope, format)
}

// sealBody seals one plaintext the way privatebin.js would: fixed salt and
// IV, spec-first key, raw DEFLATE, AES-GCM with the serialized adata.
func sealBody(t *testing.T, fragment string, plaintext []byte, format string) []byte {
	t.Helper()
	compressed := new(bytes.Buffer)
	w, err := flate.NewWriter(compressed, flate.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(plaintext); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	salt, iv := []byte("recon.64"), []byte("salty-iv-16byte!")
	adata := []any{
		[]any{
			base64.StdEncoding.EncodeToString(iv),
			base64.StdEncoding.EncodeToString(salt),
			100000, 256, 128, "aes", "gcm", "zlib",
		},
		format, 0, 0,
	}
	aad, err := json.Marshal(adata)
	if err != nil {
		t.Fatal(err)
	}
	rawKey, err := b58Fragment(fragment)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := pbkdf2.Key(sha256.New, string(rawKey), salt, 100000, 32)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, len(iv))
	if err != nil {
		t.Fatal(err)
	}
	ct := gcm.Seal(nil, iv, compressed.Bytes(), aad)

	body, err := json.Marshal(pasteResponse{Adata: adata, CT: base64.StdEncoding.EncodeToString(ct)})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// pasteServer serves one canned response body for any paste API request.
func pasteServer(t *testing.T, body []byte) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL
}

func TestFetchPasteDecryptsSealedMarkdown(t *testing.T) {
	content := "##Download links\n- https://fuckingfast.co/abc123#Test.Game.part01.rar\n"
	srv, base := pasteServer(t, sealPaste(t, "9Y9ict9wcefNHCNtQ7nnwJYAsE8aVXbYqt2Qt9KRpWFS", content, "markdown"))

	got, err := FetchPaste(context.Background(), srv.Client(), base+"/?be1504920b379728#9Y9ict9wcefNHCNtQ7nnwJYAsE8aVXbYqt2Qt9KRpWFS")
	if err != nil {
		t.Fatalf("FetchPaste() error: %v", err)
	}
	if got != content {
		t.Fatalf("FetchPaste() = %q, want the sealed content", got)
	}
}

func TestFetchPasteDecryptsTheRealProductionPaste(t *testing.T) {
	body, err := os.ReadFile("testdata/paste_zelda.json")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := splitPasteURL(zeldaPasteURL)
	if err != nil {
		t.Fatal(err)
	}
	content, err := decodePasteResponse(body, parsed.key)
	if err != nil {
		t.Fatalf("decodePasteResponse() error: %v", err)
	}
	if !strings.Contains(content, "##Download links") {
		t.Fatalf("content does not open with its section header: %q", content[:80])
	}
	if strings.Count(content, "https://fuckingfast.co/") != 9 {
		t.Fatalf("content = %q, want the 9 zelda links", content)
	}
	if !strings.Contains(content, "part09.rar") {
		t.Fatalf("content = %q, want the last part", content)
	}
}

func TestFetchPasteErrors(t *testing.T) {
	fragment := "9Y9ict9wcefNHCNtQ7nnwJYAsE8aVXbYqt2Qt9KRpWF9"
	body := sealPaste(t, fragment, "irrelevant", "markdown")
	srv, _ := pasteServer(t, body)
	client := srv.Client()
	ctx := context.Background()

	t.Run("missing fragment", func(t *testing.T) {
		_, err := FetchPaste(ctx, client, srv.URL+"/?af83d86844fcbfce")
		if !errors.Is(err, ErrPasteKey) {
			t.Fatalf("FetchPaste() error = %v, want ErrPasteKey", err)
		}
	})

	t.Run("wrong key", func(t *testing.T) {
		_, err := FetchPaste(ctx, client, srv.URL+"/?af83d86844fcbfce#WrongKeyWrongKeyWrongKeyWrongKeyW")
		if !errors.Is(err, ErrPasteKey) {
			t.Fatalf("FetchPaste() error = %v, want ErrPasteKey", err)
		}
		if !strings.Contains(err.Error(), "#key") {
			t.Fatalf("FetchPaste() error = %v, want the copy-the-key hint", err)
		}
	})

	t.Run("paste id missing", func(t *testing.T) {
		_, err := FetchPaste(ctx, client, srv.URL+"/#"+fragment)
		if !errors.Is(err, ErrPasteFormat) {
			t.Fatalf("FetchPaste() error = %v, want ErrPasteFormat", err)
		}
	})

	t.Run("service error message", func(t *testing.T) {
		status, _ := json.Marshal(map[string]any{"status": 1, "id": "af83d86844fcbfce", "message": "Invalid paste ID"})
		errSrv, base := pasteServer(t, status)
		_, err := FetchPaste(ctx, errSrv.Client(), base+"/?af83d86844fcbfce#"+fragment)
		if err == nil || !strings.Contains(err.Error(), "Invalid paste ID") {
			t.Fatalf("FetchPaste() error = %v, want the service message", err)
		}
	})

	t.Run("non-JSON answer", func(t *testing.T) {
		htmlSrv, base := pasteServer(t, []byte("<html><title>just a moment</title></html>"))
		_, err := FetchPaste(ctx, htmlSrv.Client(), base+"/?af83d86844fcbfce#"+fragment)
		if !errors.Is(err, ErrPasteFormat) {
			t.Fatalf("FetchPaste() error = %v, want ErrPasteFormat", err)
		}
	})

	t.Run("unsupported cipher spec", func(t *testing.T) {
		cbc := []byte(`{"status":0,"id":"af83d86844fcbfce","adata":[["c2FsdA==","aXZpdg==",100000,256,128,"aes","cbc","zlib"],"markdown",0,0],"v":2,"ct":"AAAA"}`)
		cbcSrv, base := pasteServer(t, cbc)
		_, err := FetchPaste(ctx, cbcSrv.Client(), base+"/?af83d86844fcbfce#"+fragment)
		if !errors.Is(err, ErrPasteFormat) || !strings.Contains(err.Error(), "aes/cbc/zlib") {
			t.Fatalf("FetchPaste() error = %v, want the unsupported cipher error", err)
		}
	})
}

func TestFetchPasteNamesTheServerPageOnHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("<html><head><title>just a moment...</title></head></html>"))
	}))
	defer srv.Close()

	_, err := FetchPaste(context.Background(), srv.Client(), srv.URL+"/?af83d86844fcbfce#9Y9ict9wcefNHCNtQ7nnwJYAsE8aVXbYqt2Qt9KRpWFS")
	if err == nil || !strings.Contains(err.Error(), `title: "just a moment..."`) {
		t.Fatalf("FetchPaste() error = %v, want the served page's title", err)
	}
}

func TestB58Fragment(t *testing.T) {
	empty, err := b58Fragment("")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(empty, make([]byte, 32)) {
		t.Fatalf("b58Fragment(\"\") = %v, want 32 NUL bytes", empty)
	}

	small, err := b58Fragment("2")
	if err != nil {
		t.Fatal(err)
	}
	if small[30] != 0 || small[31] != 1 {
		t.Fatalf("b58Fragment(\"2\") tail = %v, want a final 1 and NUL padding", small[28:])
	}

	// leading '1's decode to leading zero bytes, exactly once
	zeros, err := b58Fragment("11")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(zeros, make([]byte, 32)) {
		t.Fatalf("b58Fragment(\"11\") = %v, want the zero key", zeros)
	}

	if _, err := b58Fragment("Illegal0O"); err == nil || !strings.Contains(err.Error(), `'I'`) {
		t.Fatalf("b58Fragment(illegal) error = %v, want the invalid character", err)
	}
}

func TestSplitPasteURL(t *testing.T) {
	req, err := splitPasteURL("https://paste.fitgirl-repacks.site/?b43b344217d54267#2SLr856jMLjtpDm2Gy9jCHiPDRTa8DXSC5wEHn8hWYtB")
	if err != nil {
		t.Fatal(err)
	}
	if req.id != "b43b344217d54267" {
		t.Fatalf("id = %q", req.id)
	}
	if req.key != "2SLr856jMLjtpDm2Gy9jCHiPDRTa8DXSC5wEHn8hWYtB" {
		t.Fatalf("key = %q", req.key)
	}
	if req.api != "https://paste.fitgirl-repacks.site/?b43b344217d54267&json" {
		t.Fatalf("api = %q", req.api)
	}

	junk, err := splitPasteURL("https://paste.fitgirl-repacks.site/?a3e7aad518945c96&json#CRa9FaHTM7bdoPGfXe5k5QA4dGJfWmtwGRFw9XG7GAC8&utm_source")
	if err != nil {
		t.Fatal(err)
	}
	if junk.id != "a3e7aad518945c96" || junk.key != "CRa9FaHTM7bdoPGfXe5k5QA4dGJfWmtwGRFw9XG7GAC8" {
		t.Fatalf("junk toleration broke the split: %v", junk)
	}

	if _, err := splitPasteURL("https://paste.fitgirl-repacks.site/?a3e7aad518945c96"); err == nil ||
		!strings.Contains(err.Error(), "decryption key") {
		t.Fatalf("splitPasteURL(keyless) error = %v", err)
	}
	if _, err := splitPasteURL("https://paste.fitgirl-repacks.site#no-id"); err == nil {
		t.Fatal("splitPasteURL(idless) = nil error, want the missing id error")
	}
}

func TestPasteContent(t *testing.T) {
	markdown, err := pasteContent(`{"paste":"##Download links\n- https://fuckingfast.co/abc123#A.rar"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(markdown, "##Download links") {
		t.Fatalf("pasteContent(envelope) = %q, want the inner markdown", markdown)
	}

	plain, err := pasteContent("## Download links\n- magnet:?xt=urn:btih:x")
	if err != nil {
		t.Fatal(err)
	}
	if plain != "## Download links\n- magnet:?xt=urn:btih:x" {
		t.Fatalf("pasteContent(plain) = %q, want it verbatim", plain)
	}

	if _, err := pasteContent(`{"attachment":"aGVsbG8="}`); err == nil {
		t.Fatal("pasteContent(attachment-only) = nil error, want the no-text error")
	}
	if _, err := pasteContent(""); err == nil {
		t.Fatal("pasteContent(empty) = nil error, want the no-content error")
	}

	if _, err := pasteContent(`{"paste":broken`); err == nil ||
		!errors.Is(err, ErrPasteFormat) {
		t.Fatalf("pasteContent(bad json) error = %v, want ErrPasteFormat", err)
	}
}
