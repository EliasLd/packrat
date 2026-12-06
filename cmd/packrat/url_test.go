package main

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/EliasLd/packrat/internal/host"
	"github.com/EliasLd/packrat/internal/host/filekeeper"
	"github.com/EliasLd/packrat/internal/host/fuckingfast"
)

// lookupReg assembles the real registry without any pacing.
func lookupReg(t *testing.T) (r *host.Registry) {
	t.Helper()
	ff, err := fuckingfast.New(fuckingfast.WithMinRequestInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	return host.NewRegistry(filekeeper.New(), ff)
}

func TestLooksLikeURL(t *testing.T) {
	tests := []struct {
		arg  string
		want bool
	}{
		{"https://fitgirl-repacks.site/legend-of-zelda-ocarina-of-time/", true},
		{"http://fitgirl-repacks.site/x", true},
		{"links.txt", false},
		{"", false},
		{"./downloads/", false},
		{"ftp://x", false},
	}
	for _, tt := range tests {
		if got := looksLikeURL(tt.arg); got != tt.want {
			t.Fatalf("looksLikeURL(%q) = %v, want %v", tt.arg, got, tt.want)
		}
	}
}

// testCtx gives the loaders a background context.
func testCtx() context.Context {
	return context.Background()
}

func mustParse(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestClassifyInput(t *testing.T) {
	reg := lookupReg(t)
	tests := []struct {
		raw  string
		want inputKind
	}{
		{"https://paste.fitgirl-repacks.site/?a3e7aad518945c96#CRa9FaHTM7bdoPGfXe5k5QA4dGJfWmtwGRFw9XG7GAC8", kindPaste},
		{"https://fitgirl-repacks.site/007-first-light/", kindPage},
		{"https://www.fitgirl-repacks.site/007-first-light/", kindPage},
		{"https://filekeeper.net/sdpo8reapl9e/RDR2.___.part001.rar", kindProviderLink},
		{"https://fuckingfast.co/4l22180lwn0x#The_Legend_of_Zelda.part01.rar", kindProviderLink},
		{"https://datanodes.to/nau0h1qd6y0g/RDR2.part001.rar", kindUnknown},
		{"https://example.com/whatever", kindUnknown},
	}
	for _, tt := range tests {
		kind := classifyInput(mustParse(t, tt.raw), reg)
		if kind != tt.want {
			t.Fatalf("classifyInput(%q) = %v, want %v", tt.raw, kind, tt.want)
		}
	}
}

func TestLoadURLProviderLinkNeedsNoNetwork(t *testing.T) {
	reg := lookupReg(t)
	src, err := loadURL(testCtx(), "https://fuckingfast.co/4l22180lwn0x#Zelda.Ocarina.part01.rar", reg)
	if err != nil {
		t.Fatalf("loadURL() error: %v", err)
	}
	if len(src.links) != 1 {
		t.Fatalf("links = %d, want the single provider link", len(src.links))
	}
	if src.links[0].Name != "Zelda.Ocarina.part01.rar" {
		t.Fatalf("name = %q, want the fragment", src.links[0].Name)
	}
}

func TestLoadURLRejectsUnsupportedProviders(t *testing.T) {
	reg := lookupReg(t)
	_, err := loadURL(testCtx(), "https://datanodes.to/nau0h1qd6y0g/RDR2.part001.rar", reg)
	if err == nil || !strings.Contains(err.Error(), "provider not supported: datanodes.to") {
		t.Fatalf("loadURL() error = %v, want the unsupported-provider error", err)
	}
}

func TestResolveHostFlag(t *testing.T) {
	reg := lookupReg(t)
	tests := []struct {
		value string
		want  string
		fails bool
	}{
		{value: "filekeeper", want: "filekeeper"},
		{value: "filekeeper.net", want: "filekeeper"},
		{value: "fuckingfast.co", want: "fuckingfast"},
		{value: "datanodes", fails: true},
	}
	for _, tt := range tests {
		got, err := resolveHostFlag(reg, tt.value)
		if tt.fails {
			if err == nil || !strings.Contains(err.Error(), "known:") {
				t.Fatalf("resolveHostFlag(%q) error = %v, want the known-providers error", tt.value, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Fatalf("resolveHostFlag(%q) = %q, %v; want %q", tt.value, got, err, tt.want)
		}
	}
}

func TestSelectMirrorsPicksTheMostCompleteSet(t *testing.T) {
	reg := lookupReg(t)
	src := collectSource("paste", []byte(strings.Join([]string{
		"- https://filekeeper.net/aaaaaaaaaaaa/z1.part01.rar",
		"- https://filekeeper.net/bbbbbbbbbbbb/z1.part02.rar",
		"- https://fuckingfast.co/c11111111111#z1.part01.rar",
		"- https://fuckingfast.co/c22222222222#z1.part02.rar",
		"- https://fuckingfast.co/c33333333333#z1.part03.rar",
		"- https://datanodes.to/dddddddddddd/z1.part01.rar",
		"- https://1337x.to/torrent/z",
	}, "\n")))

	if err := selectMirrors(&src, reg, ""); err != nil {
		t.Fatalf("selectMirrors() error: %v", err)
	}
	if len(src.links) != 3 {
		t.Fatalf("links = %d, want the fullest provider's set", len(src.links))
	}
	joined := strings.Join(src.notes, "\n")
	if !strings.Contains(joined, "skipped 2 filekeeper link(s)") {
		t.Fatalf("notes = %q, want the filekeeper skip report", joined)
	}
	if !strings.Contains(joined, "2 link(s) on 1337x.to, datanodes.to") {
		t.Fatalf("notes = %q, want the unsupported-domain report", joined)
	}
}

func TestSelectMirrorsBreaksTiesByRegistrationOrder(t *testing.T) {
	reg := lookupReg(t)
	src := collectSource("paste", []byte(strings.Join([]string{
		"- https://filekeeper.net/aaaaaaaaaaaa/z1.part01.rar",
		"- https://filekeeper.net/bbbbbbbbbbbb/z1.part02.rar",
		"- https://fuckingfast.co/c11111111111#z1.part01.rar",
		"- https://fuckingfast.co/c22222222222#z1.part02.rar",
	}, "\n")))
	if err := selectMirrors(&src, reg, ""); err != nil {
		t.Fatalf("selectMirrors() error: %v", err)
	}
	if strings.Contains(src.links[0].PageURL, "fuckingfast") {
		t.Fatalf("tie picked fuckingfast: %v", src.links)
	}
}

func TestSelectMirrorsPinnedProvider(t *testing.T) {
	reg := lookupReg(t)
	src := collectSource("paste", []byte(strings.Join([]string{
		"- https://filekeeper.net/aaaaaaaaaaaa/z1.part01.rar",
		"- https://fuckingfast.co/c11111111111#z1.part01.rar",
	}, "\n")))
	if err := selectMirrors(&src, reg, "fuckingfast"); err != nil {
		t.Fatalf("selectMirrors(fuckingfast) error: %v", err)
	}
	if len(src.links) != 1 || !strings.Contains(src.links[0].PageURL, "fuckingfast") {
		t.Fatalf("pinned pick = %v, want the fuckingfast link", src.links)
	}

	empty := collectSource("paste", []byte("- https://filekeeper.net/aaaaaaaaaaaa/z1.part01.rar"))
	err := selectMirrors(&empty, reg, "fuckingfast")
	if err == nil || !strings.Contains(err.Error(), "no fuckingfast links") {
		t.Fatalf("selectMirrors(missing provider) error = %v, want the empty pick", err)
	}
}

func TestSelectMirrorsErrorsOnUnsupportedOnly(t *testing.T) {
	reg := lookupReg(t)
	src := collectSource("paste", []byte(strings.Join([]string{
		"- https://datanodes.to/dddddddddddd/z1.part01.rar",
		"- https://1337x.to/torrent/z",
	}, "\n")))
	err := selectMirrors(&src, reg, "")
	if err == nil || !strings.Contains(err.Error(), "datanodes.to") ||
		strings.Contains(err.Error(), "filekeeper") || strings.Contains(err.Error(), "fuckingfast") {
		t.Fatalf("selectMirrors(unsupported only) error = %v", err)
	}
}
