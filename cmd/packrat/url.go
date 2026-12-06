// URL input mode: the --url flag makes packrat fetch its links from the
// web instead of a links file — a game page on the repack site, one of its
// official mirror pastes, or a bare provider landing link.
package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/EliasLd/packrat/internal/engine"
	"github.com/EliasLd/packrat/internal/host"
	"github.com/EliasLd/packrat/internal/host/filekeeper"
	"github.com/EliasLd/packrat/internal/host/fuckingfast"
	"github.com/EliasLd/packrat/internal/link"
	"github.com/EliasLd/packrat/internal/repack"
)

// linkSource gathers one run's links with everything needed to report
// them: where they came from, and what was skipped on the way. Issues are
// the ordinary file-mode parse skips; notes are the URL-mode stage skips.
type linkSource struct {
	name   string // links file path or the --url value
	links  []link.Link
	issues []link.Issue
	notes  []string
}

// urlFetchClient carries the URL-mode page and paste fetches only; the
// providers keep their own hardened transports.
var urlFetchClient = &http.Client{Timeout: 30 * time.Second}

// buildLookupRegistry assembles the hosts URL mode matches providers with.
// It never resolves, so its hosts run with their defaults; the engine
// builds its own observer-wired registry for the resolve phase.
func buildLookupRegistry() (*host.Registry, error) {
	fastHost, err := fuckingfast.New()
	if err != nil {
		return nil, err
	}
	return host.NewRegistry(filekeeper.New(), fastHost), nil
}

// inputKind is what a --url value turned out to be.
type inputKind int

const (
	kindUnknown inputKind = iota
	kindPaste
	kindPage
	kindProviderLink
)

// classifyInput sorts one URL: the site's official paste service, the
// site's game pages, or any link a registered provider claims.
func classifyInput(u *url.URL, registry *host.Registry) inputKind {
	if u.Hostname() == repack.PasteHost {
		return kindPaste
	}
	if pageURL(u) {
		return kindPage
	}
	if _, err := registry.Lookup(u); err == nil {
		return kindProviderLink
	}
	return kindUnknown
}

// pageURL reports whether the URL points at the repack site's pages.
func pageURL(u *url.URL) bool {
	host := u.Hostname()
	return host == repack.PageHost || host == "www."+repack.PageHost
}

// loadURL turns one --url value into links: a paste decrypts on its own, a
// game page yields every mirror paste it embeds, and a bare provider link
// already is a link. Anything else fails with the reason.
func loadURL(ctx context.Context, raw string, registry *host.Registry) (linkSource, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return linkSource{}, fmt.Errorf("not a URL: %s", raw)
	}

	switch classifyInput(parsed, registry) {
	case kindPaste:
		content, err := repack.FetchPaste(ctx, urlFetchClient, raw)
		if err != nil {
			return linkSource{}, err
		}
		return collectSource(raw, []byte(content)), nil

	case kindPage:
		contents, notes, err := repack.FetchPage(ctx, urlFetchClient, raw)
		if err != nil {
			return linkSource{}, err
		}
		var data []byte
		for _, content := range contents {
			data = append(data, content...)
			data = append(data, '\n')
		}
		src := collectSource(raw, data)
		src.notes = notes
		return src, nil

	case kindProviderLink:
		return collectSource(raw, []byte(raw)), nil

	default:
		return linkSource{}, fmt.Errorf("provider not supported: %s — packrat handles %s; name a game page or paste instead",
			parsed.Hostname(), providerNames(registry))
	}
}

// collectSource parses one URL source's content into links and turns the
// sparse parse issues (a torrent magnet line, say) into skip notes.
func collectSource(name string, data []byte) linkSource {
	links, issues := link.Parse(data)
	src := linkSource{name: name, links: links}
	for _, issue := range issues {
		src.notes = append(src.notes, fmt.Sprintf("skipped line %d: %s", issue.Line, issue.Reason))
	}
	return src
}

// knownDomains are the domains the built-in providers claim. Matches()
// verifies them itself; this list only keeps --host and the messages
// friendly without each host exposing its domain list.
var knownDomains = []string{"filekeeper.net", "fuckingfast.co"}

// resolveHostFlag maps a --host value to a registered provider's name:
// either the provider's short name or one of its domains.
func resolveHostFlag(registry *host.Registry, value string) (string, error) {
	for _, h := range registry.Hosts() {
		if h.Name() == value {
			return h.Name(), nil
		}
	}
	for _, h := range registry.Hosts() {
		if h.Matches(&url.URL{Scheme: "https", Host: value, Path: "/code"}) {
			return h.Name(), nil
		}
	}
	return "", fmt.Errorf("unknown provider %q — known: %s", value, providerNames(registry))
}

// providerNames lists the built-in providers in preference order.
func providerNames(registry *host.Registry) string {
	names := make([]string, 0, len(knownDomains))
	for _, domain := range knownDomains {
		if resolver, err := registry.Lookup(&url.URL{Scheme: "https", Host: domain, Path: "/code"}); err == nil {
			names = append(names, fmt.Sprintf("%s (%s)", resolver.Name(), domain))
		}
	}
	return strings.Join(names, ", ")
}

// selectMirrors keeps one provider's link set per run: the same archive
// part exists on several hosters, so a second hoster's copy would download
// the identical part twice into the same directory. The provider with the
// most links wins, equal sets keep the earlier-registered provider, and a
// pinned provider overrides. Every skipped mirror is named in the notes.
func selectMirrors(src *linkSource, registry *host.Registry, pinned string) error {
	if len(src.links) == 0 {
		return nil
	}

	linksPerProvider := map[string][]link.Link{}
	unsupported := map[string]int{}
	for _, l := range src.links {
		page, parseErr := url.Parse(l.PageURL)
		if parseErr != nil {
			unsupported[l.PageURL]++
			continue
		}
		resolver, lookupErr := registry.Lookup(page)
		if lookupErr != nil {
			unsupported[page.Hostname()]++
			continue
		}
		linksPerProvider[resolver.Name()] = append(linksPerProvider[resolver.Name()], l)
	}
	if len(linksPerProvider) == 0 {
		return fmt.Errorf("none of the %s mirrors is a supported provider — found: %s", src.name, sortedDomains(unsupported))
	}

	if len(unsupported) > 0 {
		total := 0
		domains := []string{}
		for domain, count := range unsupported {
			total += count
			domains = append(domains, domain)
		}
		sort.Strings(domains)
		src.notes = append(src.notes, fmt.Sprintf("skipped %d link(s) on %s: no registered host",
			total, strings.Join(domains, ", ")))
	}

	picked, notes, err := pickProvider(src.name, linksPerProvider, registry, pinned)
	if err != nil {
		return err
	}
	src.links = linksPerProvider[picked]
	src.notes = append(src.notes, notes...)
	return nil
}

// pickProvider chooses the provider for the run and reports the skipped
// mirrors. A pinned provider must have links of its own.
func pickProvider(source string, linksPerProvider map[string][]link.Link, registry *host.Registry, pinned string) (string, []string, error) {
	hostNames := []string{}
	for _, h := range registry.Hosts() {
		hostNames = append(hostNames, h.Name())
	}

	if pinned != "" {
		if len(linksPerProvider[pinned]) == 0 {
			return "", nil, fmt.Errorf("no %s links among the %s mirrors", pinned, source)
		}
		for _, name := range hostNames {
			if name != pinned && len(linksPerProvider[name]) > 0 {
				return pinned, []string{fmt.Sprintf("skipped %d %s link(s): --host %s was requested",
					len(linksPerProvider[name]), name, pinned)}, nil
			}
		}
		return pinned, nil, nil
	}

	// most links win; the registry order breaks ties
	sort.SliceStable(hostNames, func(i, j int) bool {
		return len(linksPerProvider[hostNames[i]]) > len(linksPerProvider[hostNames[j]])
	})
	picked := hostNames[0]

	notes := make([]string, 0, len(hostNames))
	for _, name := range hostNames {
		if name == picked || len(linksPerProvider[name]) == 0 {
			continue
		}
		notes = append(notes, fmt.Sprintf("skipped %d %s link(s): downloading from %s instead",
			len(linksPerProvider[name]), name, picked))
	}
	return picked, notes, nil
}

// sortedDomains renders unsupported mirror domains with their link counts.
func sortedDomains(unsupported map[string]int) string {
	domains := make([]string, 0, len(unsupported))
	for domain := range unsupported {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	parts := make([]string, 0, len(domains))
	for _, domain := range domains {
		parts = append(parts, fmt.Sprintf("%d link(s) on %s", unsupported[domain], domain))
	}
	return strings.Join(parts, ", ")
}

// looksLikeURL reports whether an argument is an http(s) URL: such an
// argument takes the --url track instead of being read as a file path.
func looksLikeURL(arg string) bool {
	return strings.HasPrefix(arg, "http://") || strings.HasPrefix(arg, "https://")
}

// urlRun loads one --url source and dispatches it like links from a file.
func urlRun(ctx context.Context, cancel context.CancelFunc, raw, hostFlag string, dryRun bool, opt engine.Options, plain bool) error {
	registry, err := buildLookupRegistry()
	if err != nil {
		return err
	}

	pinned := ""
	if hostFlag != "" {
		if pinned, err = resolveHostFlag(registry, hostFlag); err != nil {
			return err
		}
	}

	src, err := loadURL(ctx, raw, registry)
	if err != nil {
		return err
	}
	if err := selectMirrors(&src, registry, pinned); err != nil {
		return err
	}
	if len(src.links) == 0 {
		return fmt.Errorf("no usable links in %s", src.name)
	}
	if dryRun {
		return preview(src)
	}
	return runLinks(ctx, cancel, src, opt, plain)
}
