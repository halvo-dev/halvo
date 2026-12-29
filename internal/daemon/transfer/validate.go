//go:build linux || darwin

package transfer

import (
	"math"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/shared/ids"
)

// MaxAttempt is the last attempt: the first and up to 3 retries (D10).
const MaxAttempt = 4

var errInvalid = failure("validation_failed")

func validAttempt(a uint32) bool { return a >= 1 && a <= MaxAttempt }

// ValidatePrepare checks every receiver-owned field of a PrepareTransferIn
// (S-04 binding is the caller's: the command reached this node).
func ValidatePrepare(p *daemonv1.PrepareTransferIn) error {
	spec := p.GetServerSpec()
	if p == nil || !ids.Valid(ids.Transfer, p.GetTransferId()) || !validAttempt(p.GetAttempt()) || spec == nil ||
		!ids.Valid(ids.Server, spec.GetServerId()) || spec.GetGeneration() == 0 || p.GetExpectedBytes() > math.MaxInt64 ||
		!ids.Valid(ids.Node, p.GetSourceNodeId()) || p.GetTokenJti() == "" || len(p.GetTokenJti()) > 64 || !printable(p.GetTokenJti()) ||
		p.GetExpectedRepositoryBytes() > math.MaxInt64 {
		return errInvalid
	}
	repo := p.GetRepository()
	if p.GetTakeNodeLocalRepository() {
		if !ids.Valid(ids.BackupRepository, p.GetRepositoryId()) || repo == nil || repo.GetKind() != daemonv1.RepositoryKind_REPOSITORY_KIND_NODE_LOCAL ||
			repo.GetRepositoryId() != p.GetRepositoryId() || repo.GetUrl() != "" || repo.GetUser() != "" || repo.GetCredential() != "" ||
			repo.GetPassword() == "" || len(repo.GetPassword()) > 4096 || len(repo.GetCaPem()) != 0 {
			return errInvalid
		}
	} else if p.GetRepositoryId() != "" || repo != nil || p.GetExpectedRepositoryBytes() != 0 {
		return errInvalid
	}
	if len(spec.GetMounts()) > 32 {
		return errInvalid
	}
	for _, m := range spec.GetMounts() {
		if !ids.Valid(ids.Mount, m.GetMountId()) || !ValidMountPath(m.GetSourcePath()) || !ValidMountPath(m.GetTargetPath()) || !strings.HasPrefix(m.GetTargetPath(), "/mnt/") {
			return errInvalid
		}
	}
	return nil
}

// ValidMountPath applies SPEC-0011 D47(5) to an absolute mount path: valid
// UTF-8, every segment at most 255 bytes and the whole path at most 4096
// bytes, no empty, "." or ".." segment, no trailing slash and no control
// character (C0, DEL and C1). Spaces, non-ASCII and dot-prefixed names are
// allowed. The mount rules themselves (roots, targets below /mnt/) are
// TASK-0108's.
func ValidMountPath(p string) bool {
	if len(p) < 2 || len(p) > 4096 || p[0] != '/' || !utf8.ValidString(p) || strings.HasSuffix(p, "/") {
		return false
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." || len(seg) > 255 {
			return false
		}
		for _, r := range seg {
			if unicode.IsControl(r) {
				return false
			}
		}
	}
	return true
}

// ValidateOut checks a TransferOut.
func ValidateOut(t *daemonv1.TransferOut) error {
	if t == nil || !ids.Valid(ids.Transfer, t.GetTransferId()) || !validAttempt(t.GetAttempt()) || !ids.Valid(ids.Server, t.GetServerId()) ||
		!ids.Valid(ids.Node, t.GetTargetNodeId()) || t.GetTargetUrl() == "" || len(t.GetTargetUrl()) > 2048 || !strings.HasPrefix(t.GetTargetUrl(), "https://") ||
		len(t.GetTargetSpkiSha256()) != 32 || t.GetToken() == "" || len(t.GetToken()) > 4096 {
		return errInvalid
	}
	// N6: an https origin only: no user info, path, query or fragment.
	if u, err := url.Parse(t.GetTargetUrl()); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.HasSuffix(t.GetTargetUrl(), "?") || strings.HasSuffix(t.GetTargetUrl(), "#") {
		return errInvalid
	}
	if t.GetTakeNodeLocalRepository() != (t.GetRepositoryId() != "") || (t.GetRepositoryId() != "" && !ids.Valid(ids.BackupRepository, t.GetRepositoryId())) {
		return errInvalid
	}
	return nil
}

// ValidateCommit checks a CommitTransferIn.
func ValidateCommit(c *daemonv1.CommitTransferIn) error {
	if c == nil || !ids.Valid(ids.Transfer, c.GetTransferId()) || !validAttempt(c.GetAttempt()) || !ids.Valid(ids.Server, c.GetServerId()) || len(c.GetRepositoryCredentials()) > 16 {
		return errInvalid
	}
	for _, r := range c.GetRepositoryCredentials() {
		if !ids.Valid(ids.BackupRepository, r.GetRepositoryId()) || r.GetKind() != daemonv1.RepositoryKind_REPOSITORY_KIND_GATEWAY {
			return errInvalid
		}
	}
	return nil
}

// ValidateCancel checks a CancelTransfer.
func ValidateCancel(c *daemonv1.CancelTransfer) error {
	if c == nil || !ids.Valid(ids.Transfer, c.GetTransferId()) || !ids.Valid(ids.Server, c.GetServerId()) {
		return errInvalid
	}
	return nil
}

func printable(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
