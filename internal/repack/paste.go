// Package repack turns fitgirl-repacks.site game pages and the mirror
// pastes they embed into plain markdown link lists packrat can parse.
//
// The pastes are PrivateBin shares: the server only stores an encrypted
// blob, the decryption key rides in the URL fragment and never leaves the
// machine. The whole protocol runs on the standard library.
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
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// PasteHost is the host of the site's official PrivateBin service. The CLI
// classifier routes paste URLs here; every other host must stay out.
const PasteHost = "paste.fitgirl-repacks.site"

// ErrPasteKey marks a missing or wrong decryption key in a paste URL.
var ErrPasteKey = errors.New("wrong paste key")

// ErrPasteFormat marks data that does not follow the expected PrivateBin
// paste format.
var ErrPasteFormat = errors.New("unexpected paste format")

// fetchUA is the browser persona the plain HTTP fetches use.
const fetchUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"

// FetchPaste downloads one PrivateBin paste and returns its decrypted text.
// The paste URL must carry its decryption key in the fragment; every local
// fetch keeps the key on the machine and only the encrypted blob travels.
func FetchPaste(ctx context.Context, client *http.Client, pasteURL string) (string, error) {
	req, err := splitPasteURL(pasteURL)
	if err != nil {
		return "", err
	}
	body, err := fetchOnce(ctx, client, req.api, "application/json")
	if err != nil {
		return "", fmt.Errorf("fetch paste: %w", err)
	}
	content, err := decodePasteResponse(body, req.key)
	if err != nil {
		return "", fmt.Errorf("paste %s: %w", req.id, err)
	}
	return content, nil
}

// splitPasteURL takes a paste link of the shape
// scheme://host/?<paste id>#<base58 key> apart into its API endpoint and
// its decryption key. Extra query tokens (a pasted &json) and extra
// fragment data (a pasted &utm_source) are tolerated and dropped.
func splitPasteURL(pasteURL string) (pasteRequest, error) {
	parsed, err := parsePlainURL(pasteURL)
	if err != nil {
		return pasteRequest{}, err
	}
	id := strings.SplitN(parsed.RawQuery, "&", 2)[0]
	if id == "" {
		return pasteRequest{}, fmt.Errorf("%w: %s carries no paste id", ErrPasteFormat, pasteURL)
	}
	key := strings.SplitN(parsed.Fragment, "&", 2)[0]
	if key == "" {
		return pasteRequest{}, fmt.Errorf("%w: missing decryption key — copy the whole paste link including the #fragment part", ErrPasteKey)
	}
	return pasteRequest{
		api: fmt.Sprintf("%s://%s/?%s&json", parsed.Scheme, parsed.Host, id),
		id:  id,
		key: key,
	}, nil
}

// pasteRequest holds the pieces of one PrivateBin paste: where its API
// answers and with which URL-local key it decrypts.
type pasteRequest struct {
	api string
	id  string
	key string
}

// pasteResponse is the PrivateBin API answer for a paste and its comments.
type pasteResponse struct {
	Status         int    `json:"status"`
	Message        string `json:"message"`
	ID             string `json:"id"`
	Adata          []any  `json:"adata"` // adata[0] = cipher spec [iv, salt, iterations, key bits, tag bits, cipher, mode, compression]
	CT             string `json:"ct"`
	Attachment     string `json:"attachment,omitempty"`
	AttachmentName string `json:"attachment_name,omitempty"`
}

// decodePasteResponse decrypts a PrivateBin v2 API answer: the key is the
// base58 fragment, NUL-padded to 32 bytes; a PBKDF2-SHA256 derivation (the
// spec's own iteration count) produces the AES-GCM key, the serialized
// adata authenticates the blob, and the payload is a raw DEFLATE stream
// (the spec calls the mode "zlib"), optionally wrapped in a {"paste":
// "..."} envelope for markdown pastes.
func decodePasteResponse(body []byte, key string) (string, error) {
	var res pasteResponse
	if err := json.Unmarshal(body, &res); err != nil {
		return "", fmt.Errorf("%w: paste service answered non-JSON", ErrPasteFormat)
	}
	if res.Status != 0 {
		if res.Message != "" {
			return "", fmt.Errorf("paste service error: %s", res.Message)
		}
		return "", fmt.Errorf("paste service error: status %d", res.Status)
	}
	if len(res.Adata) < 2 {
		return "", fmt.Errorf("%w: encryption metadata missing", ErrPasteFormat)
	}
	aad, err := json.Marshal(res.Adata)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPasteFormat, err)
	}
	spec, ok := res.Adata[0].([]any)
	if !ok || len(spec) != 8 {
		return "", fmt.Errorf("%w: unknown cipher spec %v", ErrPasteFormat, res.Adata[0])
	}
	cipherName, _ := spec[5].(string)
	mode, _ := spec[6].(string)
	compression, _ := spec[7].(string)
	if !strings.EqualFold(cipherName, "aes") || !strings.EqualFold(mode, "gcm") || !strings.EqualFold(compression, "zlib") {
		return "", fmt.Errorf("%w: unsupported cipher %s/%s/%s", ErrPasteFormat, cipherName, mode, compression)
	}
	salt, err := base64Field(spec[1])
	if err != nil {
		return "", fmt.Errorf("%w: salt: %v", ErrPasteFormat, err)
	}
	iv, err := base64Field(spec[0])
	if err != nil {
		return "", fmt.Errorf("%w: iv: %v", ErrPasteFormat, err)
	}
	keyBits, ok := spec[3].(float64)
	iters, itersOK := spec[2].(float64)
	if !ok || keyBits <= 0 || !itersOK || iters <= 0 {
		return "", fmt.Errorf("%w: unknown key derivation %v", ErrPasteFormat, spec[2:4])
	}
	ct, err := base64.StdEncoding.DecodeString(res.CT)
	if err != nil {
		return "", fmt.Errorf("%w: ciphertext: %v", ErrPasteFormat, err)
	}

	rawKey, err := b58Fragment(key)
	if err != nil {
		return "", err
	}
	derived, err := pbkdf2.Key(sha256.New, string(rawKey), salt, int(iters), int(keyBits)/8)
	if err != nil {
		return "", fmt.Errorf("%w: key derivation: %v", ErrPasteFormat, err)
	}
	block, err := aes.NewCipher(derived)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPasteFormat, err)
	}
	gcm, err := cipher.NewGCMWithNonceSize(block, len(iv))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPasteFormat, err)
	}
	plain, err := gcm.Open(nil, iv, ct, aad)
	if err != nil {
		return "", fmt.Errorf("%w: decryption failed — the URL fragment must be the paste's own #key, copy the whole link", ErrPasteKey)
	}

	deflated := flate.NewReader(bytes.NewReader(plain))
	content, err := io.ReadAll(deflated)
	if err != nil {
		return "", fmt.Errorf("%w: decompressing: %v", ErrPasteFormat, err)
	}
	return pasteContent(string(content))
}

// b58Fragment decodes a base58 key fragment (Bitcoin alphabet) and
// left-pads the result with NUL bytes to 32, as PrivateBin's getPasteKey
// does: shorter decodes belong to keys with leading zero bytes.
const b58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"

func b58Fragment(fragment string) ([]byte, error) {
	// leading zero bytes are encoded as leading '1's outside the number,
	// the same way the base58 library decodes them
	zeros := len(fragment) - len(strings.TrimLeft(fragment, string(b58Alphabet[0])))
	out := make([]byte, 0, 32)
	for i := zeros; i < len(fragment); i++ {
		value := strings.IndexByte(b58Alphabet, fragment[i])
		if value < 0 {
			return nil, fmt.Errorf("%w: invalid base58 character %q", ErrPasteKey, fragment[i])
		}
		carry := value
		for j := len(out) - 1; j >= 0; j-- {
			carry += 58 * int(out[j])
			out[j] = byte(carry % 256)
			carry /= 256
		}
		for carry > 0 {
			out = append([]byte{byte(carry % 256)}, out...)
			carry /= 256
		}
	}
	out = append(make([]byte, zeros), out...)
	for len(out) < 32 {
		out = append([]byte{0}, out...)
	}
	return out, nil
}

// base64Field turns one base64-encoded adata element into bytes.
func base64Field(field any) ([]byte, error) {
	text, _ := field.(string)
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// pasteContent unwraps the inner payload: markdown pastes travel as a
// {"paste": "..."} object, plain pastes as the raw text itself.
func pasteContent(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("%w: paste carries no content", ErrPasteFormat)
	}
	if !strings.HasPrefix(raw, "{") {
		return raw, nil
	}
	var envelope struct {
		Paste string `json:"paste"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return "", fmt.Errorf("%w: %v", ErrPasteFormat, err)
	}
	if envelope.Paste == "" {
		return "", fmt.Errorf("%w: paste carries no text", ErrPasteFormat)
	}
	return envelope.Paste, nil
}

// parsePlainURL parses an http(s) URL for fetches, with a clear error for
// anything else.
func parsePlainURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.Host == "" {
		return nil, fmt.Errorf("%w: not an http(s) URL: %s", ErrPasteFormat, raw)
	}
	return parsed, nil
}

// titleRe finds a page's <title>, used in error messages to carry the
// page's own name — the same evidence-first pattern the resolvers use.
var titleRe = regexp.MustCompile(`(?i)<title>(.*?)</title>`)

// pageTitle returns a page's collapsed, bounded <title>, empty when absent.
func pageTitle(body []byte) string {
	m := titleRe.FindSubmatch(body)
	if m == nil {
		return ""
	}
	title := strings.Join(strings.Fields(string(m[1])), " ")
	const max = 160
	if len(title) > max {
		title = title[:max] + "..."
	}
	return title
}

// fetchOnce GETs one URL and returns its body. Non-200 answers name the
// HTTP status and, when present, the served page's own title.
func fetchOnce(ctx context.Context, client *http.Client, rawURL, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", fetchUA)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if title := pageTitle(body); title != "" {
			return nil, fmt.Errorf("HTTP %d (title: %q)", resp.StatusCode, title)
		}
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return body, nil
}
