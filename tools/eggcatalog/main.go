// Command eggcatalog builds, verifies and signs Halvo's egg catalog at
// eggs.halvo.dev (SPEC-0012 D24 as amended on 2026-12-16, TASK-0619;
// docs/release/egg-catalog.md).
//
//	eggcatalog build -out DIR -issued-at RFC3339 [-expires-at RFC3339] [-catalog FILE] [-cache DIR]
//	eggcatalog verify -dir DIR [-unsigned] [-pubkey FILE] [-base-url URL]
//	eggcatalog sign -dir DIR -reference DIR -pubkey FILE -seckey FILE [-sigs FILE] [-minisign PATH]
//	eggcatalog assets -dir DIR -out DIR [-pubkey FILE]
//	eggcatalog check-live [-url URL] [-pubkey FILE] [-warn-days N] [-eggs=false]
//
// CI runs build and check-live only; it never signs, holds a key or
// uploads. sign runs as Jonas's signing user with the key from the offline
// image; the password is entered only at minisign's prompt.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
	"github.com/halvo/halvo/internal/shared/release"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "eggcatalog:", err)
		os.Exit(1)
	}
}

const usage = "usage: eggcatalog build|verify|sign|assets|check-live [flags] (docs/release/egg-catalog.md)"

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	cmd, args := args[0], args[1:]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stdout)
	switch cmd {
	case "build":
		o := buildOptions{Stdout: stdout}
		fs.StringVar(&o.Catalog, "catalog", "tools/eggcatalog/catalog.yaml", "catalog definition")
		fs.StringVar(&o.Out, "out", "", "output directory (new, empty or an earlier build)")
		issued := fs.String("issued-at", "", "issued_at (RFC 3339)")
		expires := fs.String("expires-at", "", "expires_at (RFC 3339, at most 30 days after issued_at; default issued_at + 30 days)")
		fs.StringVar(&o.CacheDir, "cache", "", "cache directory for upstream sources")
		if err := fs.Parse(args); err != nil {
			return err
		}
		var err error
		if o.IssuedAt, err = parseTime("-issued-at", *issued, true); err != nil {
			return err
		}
		if o.ExpiresAt, err = parseTime("-expires-at", *expires, false); err != nil {
			return err
		}
		return build(ctx, o)
	case "verify":
		dir := fs.String("dir", "", "catalog tree")
		unsigned := fs.Bool("unsigned", false, "check an unsigned tree (a build or the CI artifact): no signature, no freshness")
		pubkey := fs.String("pubkey", "", "catalog public key file (default: the built-in catalog keys)")
		base := fs.String("base-url", defaultBaseURL, "catalog base URL")
		if err := fs.Parse(args); err != nil {
			return err
		}
		tc := treeCheck{Dir: *dir, BaseURL: *base, Now: time.Now()}
		if !*unsigned {
			check, err := checker(*pubkey)
			if err != nil {
				return err
			}
			tc.Check = check
		}
		vt, err := verifyTree(tc)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "ok: %s, %d eggs, issued_at %s, expires_at %s\n", *dir, len(vt.Index.Eggs),
			vt.Index.IssuedAt.UTC().Format(time.RFC3339), vt.Index.ExpiresAt.UTC().Format(time.RFC3339))
		return nil
	case "sign":
		o := signOptions{Stdin: stdin, Stdout: stdout}
		fs.StringVar(&o.Dir, "dir", "", "the tree to sign (your build with fresh dates)")
		fs.StringVar(&o.Sigs, "sigs", "", "output file for index.json.sigs (default: <dir>/index.json.sigs)")
		fs.StringVar(&o.Reference, "reference", "", "the provenance-checked CI artifact")
		fs.StringVar(&o.PubKey, "pubkey", "", "catalog public key file")
		fs.StringVar(&o.SecKey, "seckey", "", "catalog secret key file (offline image)")
		fs.StringVar(&o.Minisign, "minisign", "minisign", "minisign executable (root-owned)")
		fs.StringVar(&o.BaseURL, "base-url", defaultBaseURL, "catalog base URL")
		if err := fs.Parse(args); err != nil {
			return err
		}
		return sign(ctx, o)
	case "assets":
		o := assetsOptions{Stdout: stdout}
		fs.StringVar(&o.Dir, "dir", "", "signed catalog tree")
		fs.StringVar(&o.Out, "out", "", "new directory for the flat release assets")
		fs.StringVar(&o.BaseURL, "base-url", defaultBaseURL, "catalog base URL")
		pubkey := fs.String("pubkey", "", "catalog public key file (default: the built-in catalog keys)")
		if err := fs.Parse(args); err != nil {
			return err
		}
		check, err := checker(*pubkey)
		if err != nil {
			return err
		}
		o.Check = check
		return assets(o)
	case "check-live":
		o := liveOptions{Client: &http.Client{}, Stdout: stdout, GitHub: os.Getenv("GITHUB_ACTIONS") == "true"}
		fs.StringVar(&o.URL, "url", defaultIndexURL, "index URL")
		fs.StringVar(&o.BaseURL, "base-url", defaultBaseURL, "catalog base URL")
		pubkey := fs.String("pubkey", "", "catalog public key file (default: the built-in catalog keys)")
		days := fs.Int("warn-days", 10, "warn when the index expires within this many days")
		fs.BoolVar(&o.Eggs, "eggs", true, "also fetch and check every egg file")
		if err := fs.Parse(args); err != nil {
			return err
		}
		check, err := checker(*pubkey)
		if err != nil {
			return err
		}
		o.Check, o.Warn = check, time.Duration(*days)*24*time.Hour
		return checkLive(ctx, o)
	}
	return errors.New(usage)
}

// checker is the catalog checker for a public key file, or the panel's
// built-in one (release.CatalogKeys) without a file.
func checker(pubkey string) (eggindex.Checker, error) {
	if pubkey == "" {
		if _, err := release.NewCatalogVerifier(); err != nil {
			return nil, errors.New("the built-in catalog key slots are empty (placeholders until Jonas enters the catalog key): pass -pubkey <catalog public key file>")
		}
		return eggindex.CatalogChecker(), nil
	}
	data, err := readLimited(pubkey, maxPublicKeyFile)
	if err != nil {
		return nil, err
	}
	k, err := release.ParsePublicKey(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", pubkey, err)
	}
	return eggindex.NewCatalogChecker(k)
}

func parseTime(name, v string, required bool) (time.Time, error) {
	if v == "" {
		if required {
			return time.Time{}, fmt.Errorf("%s is required", name)
		}
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", name, err)
	}
	return t.UTC(), nil
}
