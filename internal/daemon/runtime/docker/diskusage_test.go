package docker

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

// answering is a Docker that answers a path with a body and any other with an
// error.
func answering(t *testing.T, version, path, body string) (*Runtime, *string) {
	t.Helper()
	var query string
	c, err := client.New(client.WithHost("http://docker.test"), client.WithAPIVersion(version), client.WithHTTPClient(&http.Client{Transport: dockerTransport(func(r *http.Request) (*http.Response, error) {
		status, answer := http.StatusOK, body
		if r.URL.Path != "/v"+version+path {
			status, answer = http.StatusInternalServerError, `{"message":"unexpected request"}`
		}
		query = r.URL.RawQuery
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
	})}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return &Runtime{client: c}, &query
}

// Docker counts, on the current API and on the one before it; volumes are not
// asked for, because walking them can take minutes.
//
// Task: TASK-0581 AC-01
func TestDiskUsage(t *testing.T) {
	want := DiskUsage{Containers: 30, Images: 100, BuildCache: 7, ImagesTotal: 2, ImagesActive: 1}
	for version, body := range map[string]string{
		"1.56": `{"ImageUsage":{"ActiveCount":1,"TotalCount":2,"TotalSize":100},"ContainerUsage":{"TotalCount":2,"TotalSize":30},"BuildCacheUsage":{"TotalSize":7}}`,
		"1.48": `{"LayersSize":100,"Images":[{"Id":"a","Containers":1,"Size":60},{"Id":"b","Containers":0,"Size":60}],"Containers":[{"SizeRw":10},{"SizeRw":20}],"BuildCache":[{"Size":7}]}`,
	} {
		r, query := answering(t, version, "/system/df", body)
		got, err := r.DiskUsage(t.Context())
		if err != nil || got != want {
			t.Errorf("API %s: %+v %v", version, got, err)
		}
		if strings.Contains(*query, "volume") || !strings.Contains(*query, "type=image") {
			t.Errorf("API %s: asked for %s", version, *query)
		}
	}
	r, _ := answering(t, "1.56", "/other", "")
	if _, err := r.DiskUsage(t.Context()); err == nil {
		t.Error("no error")
	}
}

// Halvo's containers by name, with nothing of their labels, environment or
// command; the others only counted.
//
// Task: TASK-0581 AC-02
func TestContainers(t *testing.T) {
	r, query := answering(t, "1.56", "/containers/json", `[
		{"Id":"2","Names":["/halvo-b"],"Image":"game:1","State":"running","Created":60,"Command":"planted","Labels":{"halvo.server_id":"planted","token":"planted"}},
		{"Id":"3","Names":["/database"],"Image":"postgres:18","State":"running","Labels":{"nothalvo.x":"1"}},
		{"Id":"1","Names":["/halvo-a"],"Image":"game:2","State":"exited","Created":61,"Labels":{"halvo.task":"true"}}]`)
	got, others, err := r.Containers(t.Context())
	if err != nil || others != 1 || len(got) != 2 {
		t.Fatal(got, others, err)
	}
	if got[0] != (ContainerSummary{ID: "1", Name: "halvo-a", Image: "game:2", State: "exited", Created: time.Unix(61, 0)}) || got[1] != (ContainerSummary{ID: "2", Name: "halvo-b", Image: "game:1", State: "running", Created: time.Unix(60, 0)}) {
		t.Fatal(got)
	}
	if !strings.Contains(*query, "all=1") {
		t.Fatal("stopped containers were not asked for:", *query)
	}
}
