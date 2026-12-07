package backups

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/platform/clock"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestDeletedS3RepositoryAbortsActiveMultipart(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	repo := Repository{ID: ids.New(ids.BackupRepository)}
	target := Target{View: openapi.BackupTarget{Kind: openapi.GatewayS3, S3: &openapi.BackupTargetS3{Endpoint: "https://s3.example.test", Bucket: "bucket", Region: "eu-test-1", Prefix: "prefix", PathStyle: true, AccessKeyId: "fixture-id"}}}
	prefix := "prefix/" + repo.ID + "/"
	aborted, removed := false, false
	doer := s3Doer(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		switch {
		case q.Has("uploads"):
			return s3Response(fmt.Sprintf(`<ListMultipartUploadsResult><Upload><Key>%sdata/aa/%s</Key><UploadId>active</UploadId><Initiated>%s</Initiated></Upload></ListMultipartUploadsResult>`, prefix, strings.Repeat("a", 64), now.Format(time.RFC3339))), nil
		case r.Method == http.MethodDelete && q.Get("uploadId") == "active":
			aborted = true
			return s3Response(""), nil
		case q.Get("list-type") == "2":
			return s3Response(fmt.Sprintf(`<ListBucketResult><Contents><Key>%sconfig</Key><Size>5</Size></Contents></ListBucketResult>`, prefix)), nil
		case r.Method == http.MethodDelete && r.URL.Path == "/bucket/"+prefix+"config":
			removed = true
			return s3Response(""), nil
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
			return nil, nil
		}
	})
	b := &S3Backend{Clock: clock.NewManual(now), Secret: func(Target) (secret.Secret, error) { return secret.New("fixture-secret"), nil }, Open: func(context.Context, Target) (HTTPDoer, func(), error) { return doer, func() {}, nil }}
	if err := b.removeRepository(t.Context(), target, repo); err != nil || !aborted || !removed {
		t.Fatalf("abort=%v removed=%v err=%v", aborted, removed, err)
	}
}
