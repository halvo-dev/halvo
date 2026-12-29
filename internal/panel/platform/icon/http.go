package icon

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// ReadBody reads an uploaded picture into a bounded buffer. A body over
// MaxSourceBytes is ErrInvalid.
func ReadBody(r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, MaxSourceBytes+1))
	if _, over := errors.AsType[*http.MaxBytesError](err); over || len(b) > MaxSourceBytes {
		return nil, ErrInvalid
	}
	if err != nil {
		return nil, problem.New(apierrors.BadRequest, "The request body could not be read.")
	}
	return b, nil
}

var urlPattern = regexp.MustCompile(`^https://[!-~]+$`)

// ReadURL reads an IconURLRequest.
func ReadURL(r *http.Request) (string, error) {
	obj, err := jsonbody.Read(r)
	if err != nil {
		return "", err
	}
	var f jsonbody.Fields
	f.Only("", obj, "url")
	u, ok := f.String("", obj, "url", true)
	if ok && (len(u) < MinURLBytes || len(u) > MaxURLBytes || !urlPattern.MatchString(u)) {
		f.Add("/url", apierrors.ValidationFailed)
	}
	return u, f.Err()
}

// Info is the API's description of a stored icon.
func Info(i Icon) openapi.IconInfo {
	return openapi.IconInfo{ContentType: openapi.IconInfoContentTypePNG, Width: i.Width, Height: i.Height,
		SizeBytes: len(i.PNG), UpdatedAt: i.UpdatedAt.UTC()}
}

// Serve answers with the icon, or with 304 when the caller has it. Its address
// stays when the icon changes, so a browser asks again every time.
func Serve(w http.ResponseWriter, r *http.Request, i Icon) {
	serve(w, r, i, "private, no-cache")
}

// ServeVersioned is Serve for an address that changes with the picture: a
// browser keeps the picture for maxAge without asking.
func ServeVersioned(w http.ResponseWriter, r *http.Request, i Icon, maxAge time.Duration) {
	serve(w, r, i, "private, max-age="+strconv.Itoa(int(maxAge/time.Second)))
}

func serve(w http.ResponseWriter, r *http.Request, i Icon, cacheControl string) {
	h := w.Header()
	h.Set("Content-Type", "image/png")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'")
	h.Set("Cache-Control", cacheControl)
	h.Set("ETag", `"`+hex.EncodeToString(i.SHA256[:])+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(i.PNG))
}
