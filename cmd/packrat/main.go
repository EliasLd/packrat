// Command packrat fetches multi-part file downloads from file hosting
// services: it resolves landing pages to direct links and downloads every
// part concurrently, with resume support.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"

	"github.com/EliasLd/packrat/internal/download"
	"github.com/EliasLd/packrat/internal/engine"
	"github.com/EliasLd/packrat/internal/event"
	"github.com/EliasLd/packrat/internal/host"
	"github.com/EliasLd/packrat/internal/host/filekeeper"
	"github.com/EliasLd/packrat/internal/host/fuckingfast"
	"github.com/EliasLd/packrat/internal/link"
	"github.com/EliasLd/packrat/internal/ui"
)

// version is overridden at build time via -ldflags "-X main.version=..."
var version = "dev"

func main() {
	outDir := flag.String("o", "downloads", "output root directory")
	conc := flag.Int("c", 8, "download concurrency")
	resolveConc := flag.Int("rc", 3, "resolve concurrency")
	retries := flag.Int("retries", 5, "attempts per link/part")
	urlInput := flag.String("url", "", "fetch links from a fitgirl game page, mirror paste or provider link")
	hostFlag := flag.String("host", "", "restrict --url mirrors to one provider (filekeeper, fuckingfast)")
	plain := flag.Bool("plain", false, "force the plain text renderer even on a terminal")
	showVersion := flag.Bool("version", false, "print version and exit")
	dryRun := flag.Bool("dry-run", false, "print the planned download layout, resolve and download nothing")
	flag.Usage = usage
	flag.Parse()

	if *showVersion {
		fmt.Println("packrat " + version)
		return
	}

	// A positional http(s) argument takes the same track as --url: typing
	// the game page URL directly is the whole point of the feature.
	// --url still wins when both are given.
	urlTarget := ""
	if *urlInput != "" {
		if flag.NArg() > 0 {
			_, _ = fmt.Fprintln(os.Stderr, "--url replaces the links file: pass one or the other")
			usage()
			os.Exit(2)
		}
		urlTarget = *urlInput
	} else if looksLikeURL(flag.Arg(0)) {
		if flag.NArg() > 1 {
			usage()
			os.Exit(2)
		}
		urlTarget = strings.TrimSpace(flag.Arg(0))
	}

	switch {
	case urlTarget != "":
		outer, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ctx, cancel := context.WithCancel(outer)
		defer cancel()

		err := urlRun(ctx, cancel, urlTarget, *hostFlag, *dryRun, engine.Options{
			OutDir:              *outDir,
			ResolveConcurrency:  *resolveConc,
			DownloadConcurrency: *conc,
			Retries:             *retries,
			UserAgent:           fuckingfast.UserAgent,
		}, *plain)
		if err != nil && ctx.Err() == nil {
			// URL-mode failures are setup failures (bad key, unsupported
			// provider): the run never started, so the error prints here
			fmt.Fprintln(os.Stderr, errorLine(err))
		}
		if code := exitCode(ctx, err); code != 0 {
			if code == 130 {
				fmt.Fprintln(os.Stderr, warnText("interrupted — rerun the same command to resume"))
			}
			os.Exit(code)
		}
	case *dryRun:
		if flag.NArg() != 1 {
			usage()
			os.Exit(2)
		}
		src, err := loadLinksFile(flag.Arg(0))
		if err != nil {
			fatal(err)
		}
		if err := preview(src); err != nil {
			fatal(err)
		}
	case flag.NArg() == 1:
		// ctrl-c cancels the pipeline; partial downloads stay as .part
		// files and a rerun resumes them. cancel is also exposed to the
		// interactive renderer for the stop key.
		outer, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		ctx, cancel := context.WithCancel(outer)
		defer cancel()

		src, err := loadLinksFile(flag.Arg(0))
		if err != nil {
			fatal(err)
		}
		err = runLinks(ctx, cancel, src, engine.Options{
			OutDir:              *outDir,
			ResolveConcurrency:  *resolveConc,
			DownloadConcurrency: *conc,
			Retries:             *retries,
			UserAgent:           fuckingfast.UserAgent,
		}, *plain)
		if code := exitCode(ctx, err); code != 0 {
			if code == 130 {
				fmt.Fprintln(os.Stderr, warnText("interrupted — rerun the same command to resume"))
			}
			os.Exit(code)
		}
	default:
		usage()
		os.Exit(2)
	}
}

// exitCode maps a run outcome to the documented process code: 0 ok, 1 part
// failures or setup errors, 130 interrupted. Usage errors never reach it:
// the flag package reports them with exit 2 around our styled usage.
func exitCode(ctx context.Context, err error) int {
	switch {
	case err == nil:
		return 0
	case ctx.Err() != nil:
		return 130
	default:
		return 1
	}
}

// styled reports whether stderr should carry ANSI accents.
func styled() bool {
	return ui.IsTerminal(os.Stderr) && ui.IsTerminal(os.Stdout)
}

// warnText / errorLine degrade to plain text off a terminal.
func warnText(s string) string {
	if styled() {
		return ui.WarnText(s)
	}
	return s
}

func errorLine(err error) string {
	if styled() {
		return ui.FailText("error") + ": " + err.Error()
	}
	return "error: " + err.Error()
}

func fatal(err error) {
	_, _ = fmt.Fprintln(os.Stderr, errorLine(err))
	os.Exit(1)
}

func runLinks(ctx context.Context, cancel context.CancelFunc, src linkSource, opt engine.Options, plain bool) error {
	for _, issue := range src.issues {
		fmt.Fprintf(os.Stderr, "links:%d: %s\n", issue.Line, issue.Reason)
	}
	for _, note := range src.notes {
		fmt.Fprintln(os.Stderr, note)
	}
	if len(src.links) == 0 {
		return fmt.Errorf("no usable links in %s", src.name)
	}
	groups := link.Groups(src.links)

	// the renderer owns the observer; the resolver relays the same stream
	// so its rate-limit cooling shows up next to the parts' events
	var wait func()
	opt.Observe = ui.Plain(ui.PlainOptions{Out: os.Stdout, Warn: os.Stderr})
	if !plain && ui.IsTerminal(os.Stdout) {
		// the pause key toggles the download gate and reports the state
		// change as events, so both the gate and the view stay in sync
		gate := download.NewGate()
		opt.Gate = gate
		var obs event.Observer
		obs, wait = ui.Interactive(ui.InteractiveOptions{
			Out:    os.Stdout,
			Cancel: cancel,
			Toggle: func() {
				if gate.Paused() {
					gate.Resume()
					obs(event.Event{Kind: event.RunResumed})
				} else {
					gate.Pause()
					obs(event.Event{Kind: event.RunPaused})
				}
			},
		})
		opt.Observe = obs
	}

	resolver, err := fuckingfast.New(fuckingfast.WithObserve(opt.Observe))
	if err != nil {
		return err
	}
	registry := host.NewRegistry(filekeeper.New(), resolver)

	eng := engine.New(registry, opt)
	err = eng.Run(ctx, groups)
	if wait != nil { // flush the final frame before reporting the outcome
		wait()
	}
	return err
}

// loadLinksFile reads the ordinary links file into a source.
func loadLinksFile(linkFile string) (linkSource, error) {
	data, err := os.ReadFile(linkFile)
	if err != nil {
		return linkSource{}, err
	}
	links, issues := link.Parse(data)
	return linkSource{name: linkFile, links: links, issues: issues}, nil
}

// preview prints the download layout a source plans, without resolving or
// downloading anything.
func preview(src linkSource) error {
	for _, issue := range src.issues {
		fmt.Fprintf(os.Stderr, "links:%d: %s\n", issue.Line, issue.Reason)
	}
	for _, note := range src.notes {
		fmt.Fprintln(os.Stderr, note)
	}
	if len(src.links) == 0 {
		return fmt.Errorf("no usable links in %s", src.name)
	}
	groups := link.Groups(src.links)
	fmt.Println("planned download layout:")
	for _, g := range groups {
		fmt.Printf("  %s/\n", g.Name)
		for _, p := range g.Parts {
			fmt.Printf("    %s\n", p.FileName)
		}
	}
	fmt.Printf("\n%d link(s) across %d archive group(s) — dry run, nothing resolved or downloaded\n",
		len(src.links), len(groups))
	return nil
}

func usage() {
	accent, dim := plainWrap, plainWrap
	if styled() {
		accent, dim = ui.AccentText, ui.DimText
	}
	out := os.Stderr

	_, _ = fmt.Fprintf(out, "%s — fetch multi-part downloads from file hosts\n\n", accent("packrat"))
	_, _ = fmt.Fprint(out, "usage: packrat [options] links.txt  (or an http(s) URL in its place)\n")
	_, _ = fmt.Fprint(out, dim("options must come before the links file\n\n"))

	_, _ = fmt.Fprintln(out, "options:")
	row := func(name, desc string) {
		_, _ = fmt.Fprintf(out, "  %s  %s\n", accent(fmt.Sprintf("%-*s", 13, name)), desc)
	}
	row("-o dir", `output root directory (default "downloads")`)
	row("-c int", "parallel downloads (default 8)")
	row("-rc int", "parallel page resolutions (default 3)")
	row("-retries int", "attempts per part (default 5)")
	row("--plain", "never style output (pipes, CI, logs)")
	row("--url URL", "fetch links from a fitgirl game page, paste or provider link")
	row("--host NAME", "restrict --url mirrors to one provider (filekeeper, fuckingfast)")
	row("--dry-run", "print the planned layout, resolve and download nothing")
	row("--version", "print the version and exit")

	_, _ = fmt.Fprintln(out, "\nexamples:")
	example := func(cmd, note string) {
		_, _ = fmt.Fprintf(out, "  %s  %s\n", accent(fmt.Sprintf("%-*s", 35, cmd)), dim(note))
	}
	example("packrat links.txt", "fetch every part into ./downloads")
	example("packrat -o /mnt/archive links.txt", "pick another output root")
	example("packrat -c 2 -retries 8 links.txt", "gentler run for shaky connections")
	example("packrat --dry-run links.txt", "preview the layout first")
	example("packrat --plain links.txt | tee log", "scriptable output")
	example("packrat --dry-run --url <game page>", "preview a repack page's mirrors")
	example("packrat <game page URL>", "an http(s) argument takes the --url track")

	_, _ = fmt.Fprint(out, dim("\nexit codes: 0 ok · 1 some part(s) failed · 2 bad usage · 130 interrupted\n"))
}

func plainWrap(s string) string { return s }
