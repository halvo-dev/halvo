package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Artifact struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	License string `json:"license"`
	Image   string `json:"image,omitempty"`
}
type Lock struct {
	Version   int        `json:"version"`
	Artifacts []Artifact `json:"artifacts"`
}

var safeName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)
var imageRef = regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]+@sha256:[a-f0-9]{64}$`)

func (a Artifact) Validate() error {
	if !safeName.MatchString(a.ID) || a.Version == "" || a.License == "" {
		return errors.New("incomplete artifact")
	}
	if len(a.SHA256) != 64 {
		return errors.New("artifact must pin SHA-256")
	}
	if _, err := hex.DecodeString(a.SHA256); err != nil {
		return err
	}
	if a.Image != "" {
		if !imageRef.MatchString(a.Image) || !strings.HasSuffix(a.Image, a.SHA256) {
			return errors.New("image digest mismatch")
		}
		return nil
	}
	u, err := url.Parse(a.URL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return errors.New("artifact URL must be HTTPS")
	}
	return nil
}

func LoadLock(path string) (Lock, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return Lock{}, err
	}
	defer func() { _ = f.Close() }()
	var l Lock
	if err = Decode(f, &l); err != nil {
		return l, err
	}
	if l.Version != SchemaVersion {
		return l, errors.New("unsupported lock version")
	}
	seen := map[string]bool{}
	for _, a := range l.Artifacts {
		if err = a.Validate(); err != nil {
			return l, fmt.Errorf("%s: %w", a.ID, err)
		}
		if seen[a.ID] {
			return l, errors.New("duplicate artifact")
		}
		seen[a.ID] = true
	}
	for _, id := range []string{"wings", "panel", "php", "mariadb", "jdk", "yolks", "paper", "velocity", "chunky", "spark", "paper-api", "spark-api", "paper-egg", "velocity-egg"} {
		if !seen[id] {
			return l, fmt.Errorf("missing artifact %s", id)
		}
	}
	return l, nil
}

func Verify(r io.Reader, want string) error {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("artifact SHA-256 mismatch")
	}
	return nil
}

func VerifyFile(path, want string) error {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return Verify(f, want)
}

// Download publishes a file only after the complete stream has passed verification.
func Download(ctx context.Context, client *http.Client, a Artifact, dir string) error {
	if err := a.Validate(); err != nil {
		return err
	}
	if a.Image != "" {
		return errors.New("images must be pulled by digest")
	}
	destination := filepath.Join(dir, a.ID)
	if _, err := os.Lstat(destination); err == nil {
		return VerifyFile(destination, a.SHA256)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "Halvo-benchmark/1 (test fixture)")
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", a.ID, response.StatusCode)
	}
	f, err := os.CreateTemp(dir, ".download-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, h), io.LimitReader(response.Body, (2<<30)+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n > 2<<30 {
		return errors.New("artifact exceeds 2 GiB")
	}
	if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return fmt.Errorf("%s: artifact SHA-256 mismatch", a.ID)
	}
	return os.Rename(f.Name(), destination)
}

func DownloadClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.User != nil {
			return errors.New("unsafe download redirect")
		}
		return nil
	}}
}
