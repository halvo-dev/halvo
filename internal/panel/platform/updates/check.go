package updates

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	gensettings "github.com/halvo/halvo/gen/settings"
	"github.com/halvo/halvo/internal/shared/release"
)

// The release layout below a base URL (decided by TASK-0114 for SPEC-0012
// D1, D2; TASK-0113 publishes it, TASK-0115 reads it): the signed channel
// index per channel, the signed manifest per version, artifacts relative to
// the manifest's directory.
//
//	<base>/channels/<channel>.json(.sigs)
//	<base>/releases/<version>/manifest.json(.sigs)
//	<base>/releases/<version>/<artifact.url>

// IndexURL is the channel index of channel below base.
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

// FetchTimeout bounds one index or manifest request (D15: 30 s).
const FetchTimeout = 30 * time.Second

// sigsLimit bounds a .sigs document.
const sigsLimit = 16 << 10

// fetchPair fetches a signed document and its .sigs (bounded: the index
// and manifest limits of D3).
func (s *Service) fetchPair(ctx context.Context, u string) (data, sigs []byte, err error) {
	if s.Fetch == nil {
		return nil, nil, errors.New("updates: no fetch client")
	}
	if data, err = Fetch(ctx, s.Fetch, u, release.MaxManifestBytes); err != nil {
		return nil, nil, err
	}
	if sigs, err = Fetch(ctx, s.Fetch, u+".sigs", sigsLimit); err != nil {
		return nil, nil, err
	}
	return data, sigs, nil
}

// Fetch GETs u through d and returns at most limit bytes (more is an error).
func Fetch(ctx context.Context, d Doer, u string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	res, err := d.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("updates: GET %s: HTTP %d", redactURL(u), res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("updates: GET %s: larger than %d bytes", redactURL(u), limit)
	}
	return data, nil
}

func redactURL(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return "(invalid URL)"
	}
	p.User = nil
	p.RawQuery = ""
	return p.String()
}

// Check is the channel index check (D2, D9, D38(8), D48, D49(4)): the
// daily job and checkForUpdates. It fetches channels/<update.channel>.json
// from update.base_url, verifies it with the built-in keys, records it in
// the panel's own state (a Record error means the index is not trusted),
// verifies the manifest of the index's latest release and stores the
// result. A fetch failure is unreachable and keeps the last accepted index.
func (s *Service) Check(ctx context.Context) error {
	ch, err := s.channel(ctx)
	if err != nil {
		return err
	}
	base, err := s.Settings.String(ctx, nil, gensettings.UpdateBaseUrl)
	if err != nil {
		return err
	}
	now := s.Clock.Now().UTC().Truncate(time.Microsecond)
	fail := func(state openapi.UpdateIndexStateState, code apierrors.Code, keep bool) error {
		c := string(code)
		return storeIndex(ctx, s.Pool, storedIndex{Channel: ch, State: string(state), CheckedAt: &now, ErrorCode: &c}, keep)
	}
	v, err := s.Verifier()
	if err != nil {
		return fail(openapi.UpdateIndexInvalid, VerifierCode(err), true)
	}
	idx, idxSigs, err := s.fetchPair(ctx, IndexURL(base, ch))
	if err != nil {
		s.Logger.WarnContext(ctx, "Update index check: the channel index is unreachable", "error", err.Error())
		return fail(openapi.UpdateIndexUnreachable, apierrors.NetworkUnavailable, true)
	}
	var vi *release.VerifiedIndex
	err = s.withIndexState(func(sf *release.StateFile) error {
		last, err := sf.Load()
		if err != nil {
			return err
		}
		if vi, err = v.VerifyIndex(idx, idxSigs, release.IndexCheck{Channel: ch, LastIssuedAt: last.LastIssuedAt(ch)}); err != nil {
			return err
		}
		if err := sf.Record(vi); err != nil {
			return fmt.Errorf("%w: %w", errStateRecord, err)
		}
		return nil
	})
	if err != nil {
		code := VerifierCode(err)
		state := openapi.UpdateIndexInvalid
		if code == apierrors.UpdateIndexExpired {
			state = openapi.UpdateIndexExpired
		}
		s.Logger.WarnContext(ctx, "Update index check: the channel index was refused", "code", string(code), "error", err.Error())
		return fail(state, code, true)
	}
	latest := vi.Index().Latest
	mj, ms, err := s.fetchPair(ctx, ManifestURL(base, latest))
	if err != nil {
		s.Logger.WarnContext(ctx, "Update index check: the manifest is unreachable", "error", err.Error())
		return fail(openapi.UpdateIndexUnreachable, apierrors.NetworkUnavailable, true)
	}
	if _, err := v.VerifyManifest(mj, ms, vi, release.ManifestCheck{Version: latest, Installed: s.installed(), AllowDowngrade: true}); err != nil {
		code := VerifierCode(err)
		if code == apierrors.ValidationFailed {
			code = apierrors.ReleaseMismatch
		}
		return fail(openapi.UpdateIndexInvalid, code, true)
	}
	ix := vi.Index()
	if err := storeIndex(ctx, s.Pool, storedIndex{Channel: ch, State: string(openapi.UpdateIndexFresh), CheckedAt: &now,
		IssuedAt: ix.IssuedAt, ExpiresAt: ix.ExpiresAt, IndexJSON: idx, IndexSigs: idxSigs, ManifestJSON: mj, ManifestSigs: ms}, false); err != nil {
		return err
	}
	s.requestStage(ctx, ch, latest)
	return nil
}

// requestStage asks the root helper to pre-stage latest (TASK-0291) when it
// is newer than the installed panel and self-update is on, and withdraws a
// stage request otherwise. Only the version and channel cross (D10); the
// helper re-fetches and re-verifies everything and installs nothing. A
// failure is logged: the update then downloads the package itself.
func (s *Service) requestStage(ctx context.Context, ch, latest string) {
	newer, err := newerThan(latest, s.installed())
	if err != nil || !newer || s.SelfUpdate() != openapi.SelfUpdateEnabled {
		s.removeStage()
		return
	}
	if err := s.writeStage(Request{RunID: newRunID(), Version: Plain(latest), Channel: ch}); err != nil {
		s.Logger.WarnContext(ctx, "Update pre-stage not requested", "error", err.Error())
	}
}
