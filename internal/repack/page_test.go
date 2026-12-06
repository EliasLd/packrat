package repack_test

import (
	"os"
	"strings"
	"testing"

	"github.com/EliasLd/packrat/internal/repack"
)

func TestPasteRefsExtractsTheDirectLinkMirrors(t *testing.T) {
	html, err := os.ReadFile("testdata/page_007.html")
	if err != nil {
		t.Fatal(err)
	}
	refs := repack.PasteRefs(html)
	if len(refs) != 3 {
		t.Fatalf("PasteRefs() = %d refs, want the 3 direct-link pastes", len(refs))
	}
	want := []struct{ url, label string }{
		{"feeaaf2d9a976b07", "Filehoster: DataNodes"},
		{"a72b1f2a9d1a48a5", "Filehoster: FuckingFast"},
		{"28fcfce34998fed2", "Filehoster: FileKeeper.net"},
	}
	for i, w := range want {
		if !strings.Contains(refs[i].URL, "/?"+w.url+"#") {
			t.Fatalf("refs[%d].URL = %q, want paste %s in page order", i, refs[i].URL, w.url)
		}
		if refs[i].Label != w.label {
			t.Fatalf("refs[%d].Label = %q, want %q", i, refs[i].Label, w.label)
		}
	}
}

func TestPasteRefsDeduplicatesAndToleratesAnchorsWithoutPaste(t *testing.T) {
	html := []byte(`<ul>
		<li><a href="https://paste.fitgirl-repacks.site/?abc111111111#Key11111111111111111111111111111K">Filehoster: One</a></li>
		<li><a href="https://paste.fitgirl-repacks.site/?abc111111111#Key11111111111111111111111111111K">Filehoster: One (copy)</a></li>
		<li><a href="https://1337x.to/torrent/x">a torrent link</a></li>
	</ul>`)
	refs := repack.PasteRefs(html)
	if len(refs) != 1 {
		t.Fatalf("PasteRefs() = %d refs, want the deduplicated single paste", len(refs))
	}
}
