package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/halvo/halvo/internal/panel/eggindex"
)

// defaultIndexURL is the published index.
const defaultIndexURL = defaultBaseURL + "/" + indexName

// liveOptions are the inputs of `eggcatalog check-live`.
type liveOptions struct {
	URL     string
	BaseURL string
	Check   eggindex.Checker
	Client  *http.Client
	Now     func() time.Time
	// Warn is how long before expires_at the check warns.
	Warn time.Duration
	// Eggs also fetches every egg and checks it against its entry.
	Eggs bool
	// GitHub prints the warning as a GitHub Actions annotation too.
	GitHub bool
	Stdout io.Writer
}

// checkLive fetches the published index and its ".sigs" with the panel's
// limits (1 MiB index, 16 KiB signature document, the egg import limit,
// 20 s per request, at most 3 https redirects), verifies them as the panel
// accepts its default source, checks every egg file, warns when the index
// expires within o.Warn and fails once it has expired.
func checkLive(ctx context.Context, o liveOptions) error {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.BaseURL == "" {
		o.BaseURL = defaultBaseURL
	}
	client := httpsClient(o.Client)
	data, err := getLimited(ctx, client, o.URL, eggindex.MaxIndexBytes)
	if err != nil {
		return fmt.Errorf("check-live: index: %w", err)
	}
	sigs, err := getLimited(ctx, client, sigsURL(o.URL), eggindex.MaxSigsBytes)
	if err != nil {
		return fmt.Errorf("check-live: signature document: %w", err)
	}
	now := o.Now()
	idx, err := eggindex.VerifyCatalog(o.Check, data, sigs, now)
	if err != nil {
		if code := eggindex.ErrorCode(err); code != "" {
			return fmt.Errorf("check-live: %s: the panel refuses this index (%s)", o.URL, code)
		}
		return fmt.Errorf("check-live: %w", err)
	}
	if err := checkValidity(idx.IssuedAt, idx.ExpiresAt); err != nil {
		return fmt.Errorf("check-live: %w", err)
	}
	for _, e := range idx.Eggs {
		if e.EggURL != eggURL(o.BaseURL, e.ID, e.SHA256) {
			return fmt.Errorf("check-live: %s: egg_url %s is not %s", e.ID, e.EggURL, eggURL(o.BaseURL, e.ID, e.SHA256))
		}
		if !o.Eggs {
			continue
		}
		egg, err := getLimited(ctx, client, e.EggURL, eggindex.MaxEggBytes)
		if err != nil {
			return fmt.Errorf("check-live: %s: %w", e.ID, err)
		}
		if err := eggindex.CheckEgg(e, egg); err != nil {
			return fmt.Errorf("check-live: %s: %s", e.ID, eggindex.ErrorCode(err))
		}
		if err := checkStoredEgg(egg); err != nil {
			return fmt.Errorf("check-live: %s: %w", e.ID, err)
		}
	}
	left := idx.ExpiresAt.Sub(now)
	if left < o.Warn {
		msg := fmt.Sprintf("the egg catalog expires in %s (at %s): re-sign it now (docs/release/egg-catalog.md, Re-sign)",
			left.Truncate(time.Minute), idx.ExpiresAt.UTC().Format(time.RFC3339))
		_, _ = fmt.Fprintln(o.Stdout, "warning: "+msg)
		if o.GitHub {
			_, _ = fmt.Fprintln(o.Stdout, "::warning title=egg catalog::"+msg)
		}
	}
	_, _ = fmt.Fprintf(o.Stdout, "ok: %s verifies, %d eggs, issued_at %s, expires_at %s\n", o.URL, len(idx.Eggs),
		idx.IssuedAt.UTC().Format(time.RFC3339), idx.ExpiresAt.UTC().Format(time.RFC3339))
	return nil
}

// sigsURL is "<index URL>.sigs", as the panel derives it.
func sigsURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.Path += ".sigs"
	u.RawPath = ""
	return u.String()
}
