package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
	"github.com/halvo/halvo/internal/shared/safehttp"
)

// The published channel indexes on the download host (docs/release/
// get-halvo-dev.md). install.sh refuses an expired index, so a fresh
// install fails once a channel's index passes expires_at (at most
// release.MaxIndexValidity after issued_at) and no newer one is published.
const (
	channelBaseURL = "https://get.halvo.dev/channels/"
	// expiryWarning is how early release:check reminds Jonas to re-sign
	// and publish a fresh index (TASK-0516 AC-03).
	expiryWarning = 10 * 24 * time.Hour
)

var publishedChannels = []string{release.ChannelStable, release.ChannelBeta}

// errNotPublished reports HTTP 404: the document does not exist yet.
var errNotPublished = errors.New("not published")

// fetcher GETs url and returns at most limit bytes, errNotPublished for
// HTTP 404 and an error for every other failure. Tests inject one; only
// main uses the network.
type fetcher func(ctx context.Context, url string, limit int64) ([]byte, error)

// httpFetch fetches through the guarded release client (AGENTS.md §6:
// outbound HTTP only via safehttp; https only, bounded redirects, timeouts).
func httpFetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	c, err := safehttp.NewRelease(safehttp.PublicConfig{})
	if err != nil {
		return nil, err
	}
	defer c.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, safehttp.UnaryTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := c.Unary().Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errNotPublished
	default:
		return nil, fmt.Errorf("GET %s: HTTP %d", url, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("GET %s: larger than %d bytes", url, limit)
	}
	return b, nil
}

// checkChannelExpiry reads every published channel index, checks its
// signature with keys (freshness deliberately ignored, as in tools/release
// publishedIndex: an expired index must still be reported, not refused as
// unreadable) and judges expires_at against now. An expired index is an
// error; one that expires within expiryWarning, and the state where no
// channel is published yet, are notes that do not fail the criterion.
func checkChannelExpiry(ctx context.Context, fetch fetcher, keys []release.PublicKey, now time.Time) (info []string, err error) {
	var problems []string
	published := 0
	for _, channel := range publishedChannels {
		url := channelBaseURL + channel + ".json"
		data, err := fetch(ctx, url, release.MaxIndexBytes)
		if errors.Is(err, errNotPublished) {
			continue
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("cannot read the published %s channel index: %v", channel, err))
			continue
		}
		published++
		sigs, err := fetch(ctx, url+".sigs", release.MaxIndexBytes)
		if err != nil {
			problems = append(problems, fmt.Sprintf("cannot read the signatures of the published %s channel index: %v", channel, err))
			continue
		}
		// Built only once something is published: before the first
		// release a tree without production keys still gets its note.
		v, err := release.NewVerifier(keys)
		if err != nil {
			problems = append(problems, fmt.Sprintf("published %s channel index: %v", channel, err))
			continue
		}
		if _, err := v.VerifySigned(data, sigs, release.MaxIndexBytes); err != nil {
			problems = append(problems, fmt.Sprintf("published %s channel index: %v", channel, err))
			continue
		}
		idx, err := release.ParseChannelIndex(data)
		if err != nil {
			problems = append(problems, fmt.Sprintf("published %s channel index: %v", channel, err))
			continue
		}
		if idx.Channel != channel {
			problems = append(problems, fmt.Sprintf("published %s channel index names channel %q", channel, idx.Channel))
			continue
		}
		expires := idx.ExpiresAt.UTC().Format(time.RFC3339)
		left := idx.ExpiresAt.Sub(now)
		switch {
		case left <= 0:
			problems = append(problems, fmt.Sprintf("published %s channel index expired at %s: new installs fail until Jonas signs and publishes a fresh index", channel, expires))
		case left < expiryWarning:
			info = append(info, fmt.Sprintf("warning: published %s channel index expires at %s (in %.1f days): Jonas must sign and publish a fresh index before then, or new installs fail", channel, expires, left.Hours()/24))
		}
	}
	if published == 0 && len(problems) == 0 {
		info = append(info, "note: no channel index is published yet ("+channelBaseURL+"{stable,beta}.json: HTTP 404)")
	}
	return info, problemsError(problems)
}
