package repack

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// pageFixture holds the real 007 First Light "Download Mirrors" block,
// with its three direct-link pastes (DataNodes, FuckingFast, FileKeeper).
const pageFixture = "testdata/page_007.html"

// routePastes serves a canned paste API body per paste id, and a fallback
// body for any other paste.
func routePastes(t *testing.T, bodies map[string][]byte, other []byte) (*httptest.Server, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.SplitN(r.URL.RawQuery, "&", 2)[0]
		if body := bodies[id]; body != nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
			return
		}
		_, _ = w.Write(other)
	}))
	t.Cleanup(srv.Close)
	return srv, srv.URL
}

func TestFetchPageMergesEveryPaste(t *testing.T) {
	fix, err := os.ReadFile(pageFixture)
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string][]byte{}
	for id, fragment := range map[string]string{
		"feeaaf2d9a976b07": "9Y9ict9wcefNHCNtQ7nnwJYAsE8aVXbYqt2Qt9KRpWFS",
		"a72b1f2a9d1a48a5": "2aEiHhPh7UDcCYusarp8buHouR4RvqzZ4Uais44mSrtr",
		"28fcfce34998fed2": "Bhpxs5TopQze7b3S1MFmfyu998LZFv1KyTDiQNK5Fj6f",
	} {
		bodies[id] = sealPaste(t, fragment, "##Download links\n- link-of-"+id+"\n", "markdown")
	}
	// a fourth paste that carries a .torrent file instead of link text:
	// it decrypts fine and then names no text content
	attachment := sealBody(t, "4HPYAuq3fGv4E7z4B3uYrNtJ7bPnvhqRyEeaYpxFdpCU", []byte(`{"attachment":"AAEC","attachment_name":"007.torrent"}`), "-")
	_, pasteBase := routePastes(t, bodies, attachment)
	html := strings.ReplaceAll(string(fix), "https://paste.fitgirl-repacks.site", pasteBase)
	html += `<li><a href="` + pasteBase + `/?be1504920b379728#4HPYAuq3fGv4E7z4B3uYrNtJ7bPnvhqRyEeaYpxFdpCU">.torrent file only</a></li>`

	pageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(html))
	}))
	defer pageSrv.Close()

	contents, notes, err := FetchPage(context.Background(), pageSrv.Client(), pageSrv.URL)
	if err != nil {
		t.Fatalf("FetchPage() error: %v", err)
	}
	if len(contents) != 3 {
		t.Fatalf("FetchPage() = %d contents, want the 3 decodable pastes", len(contents))
	}
	for i, id := range []string{"feeaaf2d9a976b07", "a72b1f2a9d1a48a5", "28fcfce34998fed2"} {
		if !strings.Contains(contents[i], "link-of-"+id) {
			t.Fatalf("contents[%d] = %q, want paste %s in page order", i, contents[i], id)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0], ".torrent file only") {
		t.Fatalf("notes = %q, want the attachment-only paste called out", notes)
	}
}

func TestFetchPageFailsWhenNoPasteYieldsContent(t *testing.T) {
	fix, err := os.ReadFile(pageFixture)
	if err != nil {
		t.Fatal(err)
	}
	html := strings.ReplaceAll(string(fix), "https://paste.fitgirl-repacks.site", "http://dead.test")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(html))
	}))
	defer srv.Close()

	_, notes, err := FetchPage(context.Background(), srv.Client(), srv.URL)
	if err == nil || !strings.Contains(err.Error(), "no paste content") {
		t.Fatalf("FetchPage() error = %v, want the empty-pick error", err)
	}
	if len(notes) != 3 {
		t.Fatalf("notes = %q, want one per failing paste", notes)
	}
}

func TestFetchPageNamesPagesWithoutMirrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><head><title>just a moment...</title></head><body>loading</body></html>`))
	}))
	defer srv.Close()

	_, _, err := FetchPage(context.Background(), srv.Client(), srv.URL)
	if err == nil || !strings.Contains(err.Error(), "names no mirror paste") ||
		!strings.Contains(err.Error(), `title: "just a moment..."`) {
		t.Fatalf("FetchPage() error = %v, want the no-mirrors error with the page title", err)
	}
}
