package docker

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
)

// imageFiles are the entries of an image in a fake of Docker: "dir", "file",
// "loop", or "> target" for a symlink, with the target as the image has it.
type imageFiles map[string]string

// end follows every symlink on the way to p, as Docker does for a symlink at p.
// What is missing stays as it is.
func (f imageFiles) end(p string) (at string, ok bool) {
	rest := strings.Split(p, "/")
	for links := 0; len(rest) > 0; {
		next := path.Join("/", at, rest[0])
		if target, isLink := strings.CutPrefix(f[next], "> "); isLink {
			if links++; links > 255 {
				return "", false
			}
			if strings.HasPrefix(target, "/") {
				at = "/"
			}
			rest = append(strings.Split(target, "/"), rest[1:]...)
			continue
		}
		at, rest = next, rest[1:]
	}
	return at, true
}

// archive answers a request for the path of a container: HEAD with what is
// there, GET with the archive of it as well. For a symlink the answer names the
// end of the whole chain; only the archive has its own target.
func (f imageFiles) archive(r *http.Request) (status int, body, stat string) {
	if r.Method == http.MethodHead {
		defer func() { body = "" }()
	}
	name := r.URL.Query().Get("path")
	entry := f[name]
	target, isLink := strings.CutPrefix(entry, "> ")
	info := container.PathStat{Name: path.Base(name), Mode: 0o644}
	switch {
	case entry == "dir" || name == "/":
		info.Mode = os.ModeDir | 0o755
	case isLink:
		end, ok := f.end(name)
		if !ok {
			return http.StatusInternalServerError, `{"message":"too many links in ` + name + `"}`, ""
		}
		info.Mode, info.LinkTarget = os.ModeSymlink|0o777, end
	case entry == "loop":
		return http.StatusInternalServerError, `{"message":"too many links in ` + name + `"}`, ""
	case entry != "file":
		return http.StatusNotFound, `{"message":"Could not find the file ` + name + ` in container look"}`, ""
	}
	if r.Method == http.MethodGet {
		if !isLink {
			// The archive of a directory is everything below it.
			return http.StatusInternalServerError, `{"message":"the daemon read ` + name + `"}`, ""
		}
		body = linkArchive(info.Name, target)
	}
	b, err := json.Marshal(info)
	if err != nil {
		return http.StatusInternalServerError, `{"message":"marshal"}`, ""
	}
	return http.StatusOK, body, base64.StdEncoding.EncodeToString(b)
}

func linkArchive(name, target string) string {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777}); err != nil {
		panic(err)
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return b.String()
}

// The fake says about a chain of symlinks what Docker 29 says:
// TestRootImageLookIsRemoved has the same chain in a real image.
//
// Task: TASK-0558 AC-02
func TestImageFilesAnswerLikeDocker(t *testing.T) {
	files := imageFiles{"/v": "> /home/container/esc", "/home": "dir", "/home/container": "dir", "/home/container/esc": "> ../../srv/x", "/dang": "> none/../y", "/a": "> b", "/b": "> /a"}
	for p, want := range map[string]string{"/v": "/srv/x", "/home/container/esc": "/srv/x", "/dang": "/y", "/a": ""} {
		if got, ok := files.end(p); got != want || ok != (want != "") {
			t.Errorf("%s ends at %q %v, want %q", p, got, ok, want)
		}
	}
}
