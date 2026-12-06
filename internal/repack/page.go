package repack

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// PageHost is the host of the site's repack pages.
const PageHost = "fitgirl-repacks.site"

// PasteRef is one mirror paste a repack page embeds.
type PasteRef struct {
	URL   string // full paste URL, decryption key in the fragment included
	Label string // the link text, e.g. "Filehoster: DataNodes"
}

// pasteRefRe finds the page's paste anchors: any href of the paste-shape
// ?<id>#<key> referenced from the page itself. The page host is already
// trusted at this point, and staying host-agnostic keeps local rewrites
// (and future layout tweaks) working.
var pasteRefRe = regexp.MustCompile(`(?is)<a\s+href="(https?://[^"\s]*/\?[^"\s#]+#[A-Za-z0-9_-]{32,})"[^>]*>(.*?)</a>`)

// tagsRe strips HTML tags out of an anchor's own text.
var tagsRe = regexp.MustCompile(`<[^>]*>`)

// PasteRefs extracts the mirror pastes a repack page embeds, in document
// order and deduplicated. Every section of the page contributes: mirror
// pastes that later fail to yield link content degrade to skip notes at
// fetch time.
func PasteRefs(pageHTML []byte) []PasteRef {
	var refs []PasteRef
	seen := map[string]bool{}
	for _, m := range pasteRefRe.FindAllSubmatch(pageHTML, -1) {
		raw := string(m[1])
		if seen[raw] {
			continue
		}
		seen[raw] = true
		label := strings.TrimSpace(tagsRe.ReplaceAllString(string(m[2]), ""))
		refs = append(refs, PasteRef{URL: raw, Label: label})
	}
	return refs
}

// FetchPage loads a repack page, fetches and decrypts every mirror paste
// it embeds, and returns their markdown contents in page order. Individual
// paste failures degrade to notes; the page only fails when no paste
// yields any content at all.
func FetchPage(ctx context.Context, client *http.Client, pageURL string) (contents, notes []string, err error) {
	html, err := fetchOnce(ctx, client, pageURL, "text/html")
	if err != nil {
		return nil, nil, fmt.Errorf("fetch page: %w", err)
	}
	refs := PasteRefs(html)
	if len(refs) == 0 {
		noPastes := "page names no mirror paste — the layout may have changed or the repack offers no direct links"
		if title := pageTitle(html); title != "" {
			return nil, nil, fmt.Errorf("%s (title: %q)", noPastes, title)
		}
		return nil, nil, errors.New(noPastes)
	}
	for i, ref := range refs {
		content, pasteErr := FetchPaste(ctx, client, ref.URL)
		if pasteErr != nil {
			notes = append(notes, fmt.Sprintf("skipped paste %d (%s): %v", i+1, ref.Label, pasteErr))
			continue
		}
		contents = append(contents, content)
	}
	if len(contents) == 0 {
		return nil, notes, fmt.Errorf("no paste content — %s", strings.Join(notes, "; "))
	}
	return contents, notes, nil
}
