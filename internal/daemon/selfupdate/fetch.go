package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/halvo/halvo/internal/shared/release"
)

// Fetch bounds of SPEC-0012 D15.
const (
	MetaTimeout     = 30 * time.Second
	ArtifactTimeout = 10 * time.Minute
	StallTimeout    = 60 * time.Second
)

// ErrStalled is returned when an artifact download makes no progress for
// the stall timeout.
var ErrStalled = errors.New("selfupdate: artifact download stalled")

// Doer sends HTTP requests (safehttp.Doer, or a test-origin client).
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Fetcher downloads release files below Base, the daemon's --release-url
// (D15: never a URL from the panel).
type Fetcher struct {
	Base string
	// Unary fetches index and manifest documents; Stream the artifact.
	Unary, Stream Doer
	// Timeouts; zero uses the D15 values.
	Meta, Artifact, Stall time.Duration
}

// ValidReleaseURL checks a --release-url: https (http only when allowHTTP,
// test builds), a host, no user info, query or fragment.
func ValidReleaseURL(raw string, allowHTTP bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || len(raw) > 512 {
		return errors.New("selfupdate: --release-url must be an absolute https URL without user info, query or fragment")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !allowHTTP) {
		return errors.New("selfupdate: --release-url must use https")
	}
	return nil
}

// IndexURL is channels/<channel>.json below base.
func IndexURL(base, channel string) string {
	return strings.TrimSuffix(base, "/") + "/channels/" + channel + ".json"
}

// ManifestURL is the manifest of version below base.
func ManifestURL(base, version string) string {
	return strings.TrimSuffix(base, "/") + "/releases/" + url.PathEscape(version) + "/manifest.json"
}

// ArtifactURL is the artifact a of version below base.
func ArtifactURL(base, version string, a release.Artifact) string {
	return strings.TrimSuffix(base, "/") + "/releases/" + url.PathEscape(version) + "/" + a.URL
}

func (f *Fetcher) timeout(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

// Pair fetches a signed document and its .sigs, each within the meta
// timeout and limit bytes (D3 bounds).
func (f *Fetcher) Pair(ctx context.Context, u string, limit int64) (data, sigs []byte, err error) {
	if data, err = f.get(ctx, u, limit); err != nil {
		return nil, nil, err
	}
	if sigs, err = f.get(ctx, u+".sigs", maxSigsBytes); err != nil {
		return nil, nil, err
	}
	return data, sigs, nil
}

func (f *Fetcher) get(ctx context.Context, u string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, f.timeout(f.Meta, MetaTimeout))
	defer cancel()
	res, err := f.do(ctx, f.Unary, u)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.ContentLength > limit {
		return nil, fmt.Errorf("selfupdate: %s exceeds %d bytes", redact(u), limit)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("selfupdate: read %s: %w", redact(u), err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("selfupdate: %s exceeds %d bytes", redact(u), limit)
	}
	return data, nil
}

func (f *Fetcher) do(ctx context.Context, d Doer, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := d.Do(req)
	if err != nil {
		return nil, fmt.Errorf("selfupdate: fetch %s: %w", redact(u), err)
	}
	if res.StatusCode != http.StatusOK {
		_ = res.Body.Close()
		return nil, fmt.Errorf("selfupdate: fetch %s: HTTP %d", redact(u), res.StatusCode)
	}
	return res, nil
}

// Download streams the artifact of size bytes into w within the artifact
// timeout; a read that makes no progress for the stall timeout aborts it
// (ErrStalled), and more than size bytes is refused. progress receives the
// bytes written so far.
func (f *Fetcher) Download(ctx context.Context, u string, size int64, w io.Writer, progress func(int64)) error {
	ctx, cancel := context.WithTimeout(ctx, f.timeout(f.Artifact, ArtifactTimeout))
	defer cancel()
	stall := f.timeout(f.Stall, StallTimeout)
	stalled := make(chan struct{})
	var once sync.Once
	watchdog := time.AfterFunc(stall, func() { once.Do(func() { close(stalled) }); cancel() })
	defer watchdog.Stop()
	res, err := f.do(ctx, f.Stream, u)
	if err != nil {
		return stallErr(stalled, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.ContentLength > size {
		return fmt.Errorf("%w: %s is larger than the manifest says", release.ErrArtifactSize, redact(u))
	}
	buf := make([]byte, 64<<10)
	var n int64
	for {
		select {
		case <-stalled:
			return fmt.Errorf("%w: %s", ErrStalled, redact(u))
		default:
		}
		watchdog.Reset(stall)
		k, rerr := res.Body.Read(buf)
		if k > 0 {
			if n+int64(k) > size {
				return fmt.Errorf("%w: %s is larger than the manifest says", release.ErrArtifactSize, redact(u))
			}
			if _, err = w.Write(buf[:k]); err != nil {
				return err
			}
			n += int64(k)
			if progress != nil {
				progress(n)
			}
		}
		if errors.Is(rerr, io.EOF) {
			break
		}
		if rerr != nil {
			return stallErr(stalled, fmt.Errorf("selfupdate: read %s: %w", redact(u), rerr))
		}
	}
	if n != size {
		return fmt.Errorf("%w: %s", release.ErrArtifactSize, redact(u))
	}
	return nil
}

func stallErr(stalled chan struct{}, err error) error {
	select {
	case <-stalled:
		return fmt.Errorf("%w: %w", ErrStalled, err)
	default:
		return err
	}
}
